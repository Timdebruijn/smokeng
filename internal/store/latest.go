package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/timdebruijn/smokeng/internal/store/enc"
	"github.com/timdebruijn/smokeng/internal/tree"
)

// SeriesKey names one series: what a measurement is stored under, less its time.
type SeriesKey struct {
	TargetID, AgentID int64
	Family            tree.Family
}

// LatestIntervals returns the newest stored interval of each given series; a
// series with none is absent from the result. It is one index seek per series
// on the primary key (target, agent, family, ts), so its cost follows the
// number of series and not the number of rows kept. Only what a status needs
// is read: no series, positional or loss-mask extras.
func (s *SQLite) LatestIntervals(ctx context.Context, keys []SeriesKey) (map[SeriesKey]Measurement, error) {
	out := make(map[SeriesKey]Measurement, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	stmt, err := s.db.PrepareContext(ctx, `
		SELECT ts, sent, received, flags, samples FROM measurements
		WHERE target_id = ? AND agent_id = ? AND family = ?
		ORDER BY ts DESC LIMIT 1`)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	for _, k := range keys {
		m := Measurement{TargetID: k.TargetID, AgentID: k.AgentID, Family: k.Family}
		var blob []byte
		err := stmt.QueryRowContext(ctx, k.TargetID, k.AgentID, k.Family).
			Scan(&m.TS, &m.Sent, &m.Received, &m.Flags, &blob)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if m.Samples, err = enc.Decode(blob); err != nil {
			return nil, fmt.Errorf("store: measurement (%d,%d,%d): %w", k.TargetID, k.AgentID, m.TS, err)
		}
		out[k] = m
	}
	return out, nil
}
