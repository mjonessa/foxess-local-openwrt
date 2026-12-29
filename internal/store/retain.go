package store

import (
	"context"
	"database/sql"
	"fmt"
)

// childTables are the connection-keyed tables reaped with their
// connection. audit_events carry no conn_id and are not reaped here.
var childTables = []string{"chunks", "frames", "telemetry"}

const reapBatch = 100

// reapFinished deletes finished connections (closed != "" and closed <
// cutoff) and all their child rows, returning the per-table counts. The
// cutoff is chosen by Maintain (raw window, clamped by the rollup
// watermark). It runs in bounded batches of reapBatch connections, one
// transaction per batch, so writes land between batches.
func (s *Store) reapFinished(cutoff string) (conns, chunks, frames, tele int, err error) {
	for {
		ids, err := s.finishedConnectionIDs(cutoff, reapBatch)
		if err != nil {
			return conns, chunks, frames, tele, err
		}
		if len(ids) == 0 {
			return conns, chunks, frames, tele, nil
		}
		tx, err := s.db.BeginTx(context.Background(), nil)
		if err != nil {
			return conns, chunks, frames, tele, fmt.Errorf("store: reap: %w", err)
		}
		for _, id := range ids {
			for _, table := range childTables {
				n, derr := deleteChildRows(tx, table, id)
				if derr != nil {
					_ = tx.Rollback()
					return conns, chunks, frames, tele, derr
				}
				switch table {
				case "chunks":
					chunks += n
				case "frames":
					frames += n
				case "telemetry":
					tele += n
				}
			}
		}
		for _, id := range ids {
			if _, derr := tx.Exec("DELETE FROM connections WHERE id = ?", id); derr != nil {
				_ = tx.Rollback()
				return conns, chunks, frames, tele, fmt.Errorf("store: reap: %w", derr)
			}
		}
		conns += len(ids)
		if err := tx.Commit(); err != nil {
			return conns, chunks, frames, tele, fmt.Errorf("store: reap: %w", err)
		}
		if len(ids) < reapBatch {
			return conns, chunks, frames, tele, nil
		}
	}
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
