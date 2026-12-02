package store

import (
	"context"
	"fmt"

	"github.com/timdebruijn/smokeng/internal/alert"
)

// RecordAlertEvents appends transitions. It is called with whatever the
// manager is about to deliver, before delivery: the log is the record of what
// happened, and the webhook is a best effort that can be late or dropped.
func (s *SQLite) RecordAlertEvents(ctx context.Context, events []alert.Event) error {
	if len(events) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO alert_events (ts, rule_id, target_id, agent_id, family, firing, rule_name, describes, value)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, e := range events {
		if _, err := stmt.ExecContext(ctx, e.TS, e.RuleID, e.TargetID, e.AgentID, e.Family,
			e.Firing, e.RuleName, e.Describes, e.Value); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListAlertEvents returns the most recent transitions, newest first.
func (s *SQLite) ListAlertEvents(ctx context.Context, limit int) ([]alert.Event, error) {
	return s.ListAlertEventsFor(ctx, 0, limit)
}

// The filtered read has its own statement: with `? = 0 OR target_id = ?` the
// planner cannot use alert_events_target (v34) and walks the table newest
// first until the limit is met, which for a target with few events is all of it.
const (
	alertEventCols      = `SELECT id, ts, rule_id, target_id, agent_id, family, firing, rule_name, describes, value FROM alert_events`
	alertEventsAll      = alertEventCols + ` ORDER BY ts DESC, id DESC LIMIT ?`
	alertEventsOfTarget = alertEventCols + ` WHERE target_id = ? ORDER BY ts DESC, id DESC LIMIT ?`
)

// ListAlertEventsFor is ListAlertEvents for one target; 0 means every target.
// The filter is part of the query, ahead of the limit, so that limit counts
// that target's events and not the newest ones of all targets.
func (s *SQLite) ListAlertEventsFor(ctx context.Context, targetID int64, limit int) ([]alert.Event, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	query, args := alertEventsAll, []any{limit}
	if targetID != 0 {
		query, args = alertEventsOfTarget, []any{targetID, limit}
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alert.Event
	for rows.Next() {
		var e alert.Event
		if err := rows.Scan(&e.ID, &e.TS, &e.RuleID, &e.TargetID, &e.AgentID, &e.Family,
			&e.Firing, &e.RuleName, &e.Describes, &e.Value); err != nil {
			return nil, fmt.Errorf("store: read alert event: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
