package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/timdebruijn/smokeng/internal/tree"
)

// maxAckByLen bounds the name a monitoring tool passes along as the acker.
const maxAckByLen = 128

// handleStatusAck acknowledges every firing alert on one series, named by the
// key GET /api/v1/status gives it. It is how a monitoring tool passes on an
// acknowledgement made there, so it only ever acknowledges: clearing one is
// done in smokeng. An alert that is already acknowledged keeps its acker.
func (s *server) handleStatusAck(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key string `json:"key"`
		// By is who acknowledged it in the tool. A token's ack is recorded as
		// "<token name>: <by>", so it can never pass for a person's own.
		By string `json:"by"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		badRequest(w, err)
		return
	}
	targetID, agentID, family, err := parseSeriesKey(body.Key)
	if err != nil {
		badRequest(w, err)
		return
	}
	by := strings.TrimSpace(body.By)
	if len(by) > maxAckByLen || strings.IndexFunc(by, unicode.IsControl) >= 0 {
		badRequest(w, fmt.Errorf("by: at most %d characters and no control characters", maxAckByLen))
		return
	}

	var (
		sc    *Scope
		ok    bool
		acker string
	)
	if tok, isTok := apiTokenFrom(r.Context()); isTok {
		// The middleware checked the capability; the scope is the token's own.
		// Outside it the series is answered as absent, as for a read.
		if sc, ok = s.requireVisible(w, r, targetID); !ok {
			return
		}
		acker = tok.Name
		if by != "" {
			acker += ": " + by
		}
	} else {
		// A person acknowledges here as in the UI: editor on the target.
		if sc, ok = s.requireWrite(w, r, targetID); !ok {
			return
		}
		acker = s.callerName(r)
	}
	// A whole-tree scope reaches every id, including ones that name nothing:
	// a mistyped key is told so rather than acknowledging nothing in silence.
	if n, found := sc.tr.Get(targetID); !found || n.Host == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such target"})
		return
	}

	firing, acked := 0, 0
	for _, a := range s.alerts.Firing() {
		if a.TargetID != targetID || a.AgentID != agentID || a.Family != family {
			continue
		}
		firing++
		if a.Acked {
			continue
		}
		changed, err := s.alerts.Acknowledge(r.Context(), a.Rule.ID, targetID, agentID, family, true, acker)
		if err != nil {
			internalError(w, err)
			return
		}
		if changed {
			acked++
		}
	}
	writeJSON(w, http.StatusOK, map[string]int{"firing": firing, "acked": acked})
}

// parseSeriesKey reads the "target:agent:family" key of GET /api/v1/status.
func parseSeriesKey(key string) (targetID, agentID int64, family tree.Family, err error) {
	parts := strings.Split(key, ":")
	if len(parts) != 3 {
		return 0, 0, 0, fmt.Errorf("key %q: want target:agent:family, as GET /api/v1/status gives it", key)
	}
	targetID, err1 := strconv.ParseInt(parts[0], 10, 64)
	agentID, err2 := strconv.ParseInt(parts[1], 10, 64)
	family, ok := tree.ParseFamily(parts[2])
	if err1 != nil || err2 != nil || !ok || family == tree.FamilyUnknown || targetID <= 0 || agentID < 0 {
		return 0, 0, 0, fmt.Errorf("key %q: want target:agent:family, as GET /api/v1/status gives it", key)
	}
	return targetID, agentID, family, nil
}
