package api

import (
	"encoding/json"
	"fmt"
	"log"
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
	if len(by) > maxAckByLen || strings.IndexFunc(by, unsafeInName) >= 0 {
		badRequest(w, fmt.Errorf("by: at most %d characters, and no control, format or line separator characters", maxAckByLen))
		return
	}

	var (
		sc    *Scope
		ok    bool
		acker string
	)
	tok, isTok := apiTokenFrom(r.Context())
	if isTok {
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
	// A disabled target has no series in GET /api/v1/status, so no key either.
	if n, found := sc.tr.Get(targetID); !found || n.Host == nil || !n.Enabled {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such target"})
		return
	}

	firing, acked, err := s.alerts.AckSeries(r.Context(), targetID, agentID, family, acker)
	if err != nil {
		internalError(w, err)
		return
	}
	if isTok && acked > 0 {
		// The record of the change is acked_by, which a viewer cannot read;
		// the log says which token made it and from where.
		log.Printf("api-token: %q acknowledged %d alert(s) on %s from %s", tok.Name, acked, body.Key, s.clientIP(r))
	}
	writeJSON(w, http.StatusOK, map[string]int{"firing": firing, "acked": acked})
}

// unsafeInName refuses what could forge a line or reorder text where the name
// is shown: control characters, format characters such as bidi overrides, and
// the Unicode line and paragraph separators.
func unsafeInName(r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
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
