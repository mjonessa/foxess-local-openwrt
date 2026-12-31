package store

import (
	"database/sql"
	"fmt"

	"foxesslocal/internal/fullcharge"
)

// RecordFullCharge keeps one full charge (schema v16). It is written at
// once: a few rows a week, each the only record of its charge (the
// snapshots it came from are pruned with the raw frames).
func (s *Store) RecordFullCharge(ep fullcharge.Episode) error {
	if !s.checkOpen("RecordFullCharge") {
		return nil
	}
	var in sql.NullInt64
	if ep.ChargeIn >= 0 {
		in = sql.NullInt64{Int64: int64(ep.ChargeIn), Valid: true}
	}
	_, err := s.db.Exec(`INSERT INTO full_charges(start_ts, end_ts, snapshots, remain_first, remain_last, remain_max, charge_in)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, encTS(ep.Start), encTS(ep.End), ep.Snapshots, ep.RemainFirst, ep.RemainLast, ep.RemainMax, in)
	if err != nil {
		return fmt.Errorf("store: record full charge: %w", err)
	}
	return nil
}

// FullCharges are the recorded full charges, oldest first.
func (s *Store) FullCharges() ([]fullcharge.Episode, error) {
	rows, err := s.rdb.Query(`SELECT start_ts, end_ts, snapshots, remain_first, remain_last, remain_max, charge_in
		FROM full_charges ORDER BY start_ts`)
	if err != nil {
		return nil, fmt.Errorf("store: full charges: %w", err)
	}
	var out []fullcharge.Episode
	for rows.Next() {
		var (
			ep         fullcharge.Episode
			start, end string
			in         sql.NullInt64
		)
		if err := rows.Scan(&start, &end, &ep.Snapshots, &ep.RemainFirst, &ep.RemainLast, &ep.RemainMax, &in); err != nil {
			return nil, closeRows(rows, err)
		}
		if ep.Start, err = decTS(start); err != nil {
			return nil, closeRows(rows, err)
		}
		if ep.End, err = decTS(end); err != nil {
			return nil, closeRows(rows, err)
		}
		ep.ChargeIn = -1
		if in.Valid {
			ep.ChargeIn = int(in.Int64)
		}
		out = append(out, ep)
	}
	return out, closeRows(rows, rows.Err())
}
