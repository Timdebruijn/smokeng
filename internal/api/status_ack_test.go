package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"testing/fstest"
	"time"

	"github.com/timdebruijn/smokeng/internal/alert"
	"github.com/timdebruijn/smokeng/internal/auth"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// ackEnv has two customers with alerts firing on both: on hstA the fixture's
// loss rule and a second one, on hstB the fixture's rule alone.
type ackEnv struct {
	f   fixture
	mgr *alert.Manager
}

func newAckEnv(t *testing.T) ackEnv {
	t.Helper()
	f := twoCustomers(t)
	e := &statusEnv{t: t, st: f.st, mgr: alert.NewManager(f.st, nil), now: time.Now().Unix()}
	e.rule(f.hstA, "any loss", alert.MetricLoss, 0, alert.SeverityCritical)
	ctx := context.Background()
	if err := e.mgr.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{f.hstA, f.hstB} {
		for i := int64(3); i >= 1; i-- {
			e.mgr.Observe(ctx, []alert.Input{{TargetID: id, Family: tree.FamilyV4, TS: e.now - 60*i, Sent: 10, LossTrusted: true, RTTTrusted: true}})
		}
	}
	a := ackEnv{f: f, mgr: e.mgr}
	if n := len(a.firing(f.hstA)); n != 2 {
		t.Fatalf("hstA has %d firing alerts, want 2", n)
	}
	return a
}

func (a ackEnv) handler(sess *auth.Session) http.Handler {
	return New(a.f.st, Options{Alerts: a.mgr, DefaultRole: auth.RoleNone, Auth: &fakeAuth{session: sess}}, fstest.MapFS{})
}

func (a ackEnv) firing(target int64) []alert.Alert {
	var out []alert.Alert
	for _, al := range a.mgr.Firing() {
		if al.TargetID == target {
			out = append(out, al)
		}
	}
	return out
}

func key(target int64) string { return strconv.FormatInt(target, 10) + ":0:v4" }

func ackResult(t *testing.T, rec *httptest.ResponseRecorder) (firing, acked int) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("ack = %d: %s", rec.Code, rec.Body)
	}
	var b struct{ Firing, Acked int }
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	return b.Firing, b.Acked
}

func TestStatusAckWithToken(t *testing.T) {
	a := newAckEnv(t)
	h := a.handler(nil)
	tok := mint(t, a.f.st, "checkmk", nil, []string{store.CapStatus, store.CapAck}, nil)

	// Every firing alert on the series, recorded under the token's name.
	if firing, acked := ackResult(t, tokReq(h, "POST", "/api/v1/status/ack", tok.Plaintext,
		map[string]string{"key": key(a.f.hstA), "by": "tim"})); firing != 2 || acked != 2 {
		t.Errorf("firing %d acked %d, want 2 and 2", firing, acked)
	}
	for _, al := range a.firing(a.f.hstA) {
		if !al.Acked || al.AckedBy != "checkmk: tim" {
			t.Errorf("rule %q: acked %v by %q", al.Rule.Name, al.Acked, al.AckedBy)
		}
	}
	// Other series are untouched.
	for _, al := range a.firing(a.f.hstB) {
		if al.Acked {
			t.Error("acking hstA acknowledged hstB")
		}
	}
	// Again: nothing new, and the first acker stays.
	if firing, acked := ackResult(t, tokReq(h, "POST", "/api/v1/status/ack", tok.Plaintext,
		map[string]string{"key": key(a.f.hstA), "by": "someone else"})); firing != 2 || acked != 0 {
		t.Errorf("second ack: firing %d acked %d, want 2 and 0", firing, acked)
	}
	if by := a.firing(a.f.hstA)[0].AckedBy; by != "checkmk: tim" {
		t.Errorf("a repeated ack replaced the acker with %q", by)
	}
	// No by: the token's name alone. A series with nothing firing: 0 and 0.
	if _, acked := ackResult(t, tokReq(h, "POST", "/api/v1/status/ack", tok.Plaintext,
		map[string]string{"key": key(a.f.hstB)})); acked != 1 || a.firing(a.f.hstB)[0].AckedBy != "checkmk" {
		t.Errorf("ack without by: acked %d by %q", acked, a.firing(a.f.hstB)[0].AckedBy)
	}
	if firing, acked := ackResult(t, tokReq(h, "POST", "/api/v1/status/ack", tok.Plaintext,
		map[string]string{"key": strconv.FormatInt(a.f.hstA, 10) + ":0:v6"})); firing != 0 || acked != 0 {
		t.Errorf("quiet series: firing %d acked %d", firing, acked)
	}
}

func TestStatusAckRefusals(t *testing.T) {
	a := newAckEnv(t)
	h := a.handler(nil)
	statusOnly := mint(t, a.f.st, "reader", nil, []string{store.CapStatus}, nil)
	ackOnly := mint(t, a.f.st, "acker", nil, []string{store.CapAck}, nil)
	scoped := mint(t, a.f.st, "customer A", &a.f.groupA, []string{store.CapAck}, nil)
	body := map[string]string{"key": key(a.f.hstB)}

	for _, c := range []struct {
		name, method, path, bearer string
		body                       any
		want                       int
	}{
		{"status token cannot ack", "POST", "/api/v1/status/ack", statusOnly.Plaintext, body, http.StatusUnauthorized},
		{"ack token cannot read status", "GET", "/api/v1/status", ackOnly.Plaintext, nil, http.StatusUnauthorized},
		{"ack token cannot use the UI's ack", "POST", "/api/v1/alerts/ack", ackOnly.Plaintext,
			map[string]any{"rule_id": 1, "target_id": a.f.hstB}, http.StatusUnauthorized},
		{"no credentials", "POST", "/api/v1/status/ack", "", body, http.StatusUnauthorized},
		{"outside the token's scope", "POST", "/api/v1/status/ack", scoped.Plaintext, body, http.StatusNotFound},
		{"no such target", "POST", "/api/v1/status/ack", ackOnly.Plaintext, map[string]string{"key": "9999:0:v4"}, http.StatusNotFound},
		{"a group is not a series", "POST", "/api/v1/status/ack", ackOnly.Plaintext, map[string]string{"key": key(a.f.groupA)}, http.StatusNotFound},
		{"malformed key", "POST", "/api/v1/status/ack", ackOnly.Plaintext, map[string]string{"key": "7:0"}, http.StatusBadRequest},
		{"unknown family", "POST", "/api/v1/status/ack", ackOnly.Plaintext, map[string]string{"key": strconv.FormatInt(a.f.hstB, 10) + ":0:unknown"}, http.StatusBadRequest},
		{"control character in by", "POST", "/api/v1/status/ack", ackOnly.Plaintext, map[string]string{"key": key(a.f.hstB), "by": "tim\nforged"}, http.StatusBadRequest},
		{"bidi override in by", "POST", "/api/v1/status/ack", ackOnly.Plaintext, map[string]string{"key": key(a.f.hstB), "by": "tim\u202emoc"}, http.StatusBadRequest},
		{"line separator in by", "POST", "/api/v1/status/ack", ackOnly.Plaintext, map[string]string{"key": key(a.f.hstB), "by": "tim\u2028forged"}, http.StatusBadRequest},
	} {
		if rec := tokReq(h, c.method, c.path, c.bearer, c.body); rec.Code != c.want {
			t.Errorf("%s: %s %s = %d, want %d: %s", c.name, c.method, c.path, rec.Code, c.want, rec.Body)
		}
	}
	for _, al := range a.mgr.Firing() {
		if al.Acked {
			t.Errorf("a refused request acknowledged rule %q on %d", al.Rule.Name, al.TargetID)
		}
	}
	// Inside its scope the subtree token does ack.
	if _, acked := ackResult(t, tokReq(h, "POST", "/api/v1/status/ack", scoped.Plaintext,
		map[string]string{"key": key(a.f.hstA)})); acked != 2 {
		t.Errorf("scoped token in scope acked %d, want 2", acked)
	}
}

// A person reaches the route with a session and needs editor, as in the UI.
func TestStatusAckWithSession(t *testing.T) {
	a := newAckEnv(t)
	ctx := context.Background()
	g := store.Grant{Group: "team-a", TargetID: a.f.groupA, Role: "viewer"}
	if err := a.f.st.UpsertGrant(ctx, &g); err != nil {
		t.Fatal(err)
	}
	sess := &auth.Session{Subject: "u", Email: "ops@example.test", Role: auth.RoleViewer, Groups: []string{"team-a"}, Expires: 1 << 40}
	body := map[string]string{"key": key(a.f.hstA), "by": "ignored for a session"}
	if rec := tokReq(a.handler(sess), "POST", "/api/v1/status/ack", "", body); rec.Code != http.StatusForbidden {
		t.Errorf("viewer = %d, want 403: %s", rec.Code, rec.Body)
	}
	g.Role = "editor"
	if err := a.f.st.UpsertGrant(ctx, &g); err != nil {
		t.Fatal(err)
	}
	if _, acked := ackResult(t, tokReq(a.handler(sess), "POST", "/api/v1/status/ack", "", body)); acked != 2 {
		t.Errorf("editor acked %d, want 2", acked)
	}
	if by := a.firing(a.f.hstA)[0].AckedBy; by != "ops@example.test" {
		t.Errorf("acked by %q, want the session's own name", by)
	}
}

func TestIntegrationAckClassIsPostOnly(t *testing.T) {
	f := twoCustomers(t)
	srv := tokenServer(t, f, nil).(*handler).srv
	defer func() {
		if recover() == nil {
			t.Error("a GET route registered as integration-ack")
		}
	}()
	srv.routes.handle(classIntegrationAck, "GET /test/ack", func(http.ResponseWriter, *http.Request) {})
}

// The guard lives in the manager, not in the handler's view of it: an alert
// a person acknowledged keeps its acker, whoever asks for the series after.
func TestAckSeriesKeepsAnEarlierAcker(t *testing.T) {
	a := newAckEnv(t)
	ctx := context.Background()
	first := a.firing(a.f.hstA)[0]
	if _, err := a.mgr.Acknowledge(ctx, first.Rule.ID, a.f.hstA, 0, tree.FamilyV4, true, "ops@example.test"); err != nil {
		t.Fatal(err)
	}
	firing, acked, err := a.mgr.AckSeries(ctx, a.f.hstA, 0, tree.FamilyV4, "checkmk: tim")
	if err != nil || firing != 2 || acked != 1 {
		t.Fatalf("AckSeries = %d, %d, %v; want 2, 1", firing, acked, err)
	}
	for _, al := range a.firing(a.f.hstA) {
		want := "checkmk: tim"
		if al.Rule.ID == first.Rule.ID {
			want = "ops@example.test"
		}
		if al.AckedBy != want {
			t.Errorf("rule %q acked by %q, want %q", al.Rule.Name, al.AckedBy, want)
		}
	}
}

// A remote agent's series is its own key: acknowledging it leaves the local
// agent's alerts on the same target alone, and the other way round.
func TestStatusAckRemoteAgentSeries(t *testing.T) {
	a := newAckEnv(t)
	ctx := context.Background()
	e := &statusEnv{t: t, st: a.f.st, mgr: a.mgr, now: time.Now().Unix()}
	ams := e.agent("ams", nil)
	targets, err := a.f.st.ListTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tg := range targets {
		if tg.ID == a.f.hstA {
			tg.Settings.Agents = new("local ams")
			if err := a.f.st.UpsertTarget(ctx, &tg); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := a.mgr.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	for i := int64(3); i >= 1; i-- {
		a.mgr.Observe(ctx, []alert.Input{{TargetID: a.f.hstA, AgentID: ams, Family: tree.FamilyV4, TS: e.now - 60*i, Sent: 10, LossTrusted: true, RTTTrusted: true}})
	}
	tok := mint(t, a.f.st, "checkmk", nil, []string{store.CapAck}, nil)
	remote := strconv.FormatInt(a.f.hstA, 10) + ":" + strconv.FormatInt(ams, 10) + ":v4"
	if firing, acked := ackResult(t, tokReq(a.handler(nil), "POST", "/api/v1/status/ack", tok.Plaintext,
		map[string]string{"key": remote})); firing != 2 || acked != 2 {
		t.Fatalf("remote series: firing %d acked %d, want 2 and 2", firing, acked)
	}
	for _, al := range a.firing(a.f.hstA) {
		if al.Acked != (al.AgentID == ams) {
			t.Errorf("agent %d rule %q acked %v", al.AgentID, al.Rule.Name, al.Acked)
		}
	}
}

// A bad token is not rescued by a session sent with it, on the ack route too.
func TestStatusAckBadTokenWithSession(t *testing.T) {
	a := newAckEnv(t)
	admin := &auth.Session{Subject: "a", Role: auth.RoleAdmin, Expires: 1 << 40}
	if rec := tokReq(a.handler(admin), "POST", "/api/v1/status/ack", "smka_bad", map[string]string{"key": key(a.f.hstA)}); rec.Code != http.StatusUnauthorized {
		t.Errorf("bad token with an admin session = %d, want 401", rec.Code)
	}
}

// A disabled target has no series in GET /api/v1/status, so no key to ack.
func TestStatusAckDisabledTarget(t *testing.T) {
	a := newAckEnv(t)
	ctx := context.Background()
	targets, err := a.f.st.ListTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tg := range targets {
		if tg.ID == a.f.hstB {
			tg.Enabled = false
			if err := a.f.st.UpsertTarget(ctx, &tg); err != nil {
				t.Fatal(err)
			}
		}
	}
	tok := mint(t, a.f.st, "checkmk", nil, []string{store.CapAck}, nil)
	if rec := tokReq(a.handler(nil), "POST", "/api/v1/status/ack", tok.Plaintext, map[string]string{"key": key(a.f.hstB)}); rec.Code != http.StatusNotFound {
		t.Errorf("disabled target = %d, want 404: %s", rec.Code, rec.Body)
	}
}
