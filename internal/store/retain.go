package store

import (
	"context"
	"database/sql"
	"fmt"
)

// childTables are the connection-keyed tables reaped with their
// connection. audit_events carry no conn_id and are not reaped here.
var childTables = []string{"chunks", "frames", "telemetry"}

// reapBatch is how many connections one transaction reaps.
const reapBatch = 100

// reapFinished deletes finished connections (closed != "" and closed <
// cutoff) and all their child rows, returning the per-table counts. The
// cutoff is chosen by Maintain (raw window, clamped by the rollup
// watermark). Each transaction takes reapBatch connections, so writes
// land in between.
func (s *Store) reapFinished(cutoff string) (conns, chunks, frames, tele int, err error) {
	for {
		ids, err := s.finishedConnectionIDs(cutoff, reapBatch)
		if err != nil || len(ids) == 0 {
			return conns, chunks, frames, tele, err
		}
		counts, err := s.reapConns(ids)
		if err != nil {
			return conns, chunks, frames, tele, err
		}
		conns += len(ids)
		chunks += counts["chunks"]
		frames += counts["frames"]
		tele += counts["telemetry"]
	}
}

// reapConns deletes the connections and their child rows in one
// transaction, returning the child rows deleted per table.
func (s *Store) reapConns(ids []string) (map[string]int, error) {
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		return nil, fmt.Errorf("store: reap: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // a no-op once committed
	counts := make(map[string]int, len(childTables))
	for _, id := range ids {
		for _, table := range childTables {
			n, err := deleteChildRows(tx, table, id)
			if err != nil {
				return nil, err
			}
			counts[table] += n
		}
		if _, err := tx.Exec("DELETE FROM connections WHERE id = ?", id); err != nil {
			return nil, fmt.Errorf("store: reap: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: reap: %w", err)
	}
	return counts, nil
}

// finishedConnectionIDs lists up to limit finished connections closed
// before cutoff.
func (s *Store) finishedConnectionIDs(cutoff string, limit int) ([]string, error) {
	rows, err := s.db.Query(
		"SELECT id FROM connections WHERE closed != '' AND closed < ? ORDER BY closed LIMIT ?", cutoff, limit)
	if err != nil {
		return nil, fmt.Errorf("store: reap: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, closeRows(rows, err)
		}
		ids = append(ids, id)
	}
	return ids, closeRows(rows, rows.Err())
}

// deleteChildRows removes one connection's rows from a child table and
// returns the count.
func deleteChildRows(tx *sql.Tx, table, connID string) (int, error) {
	//nolint:gosec // G202: table comes from the fixed childTables list.
	n, err := tx.Exec(
		"DELETE FROM "+table+" WHERE conn_id = ?", connID)
	if err != nil {
		return 0, fmt.Errorf("store: reap %s: %w", table, err)
	}
	affected, err := n.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: reap %s: %w", table, err)
	}
	return int(affected), nil
}
