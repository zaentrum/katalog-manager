package store

import (
	"context"
	"strings"
	"time"
)

// ExplainTitles is, for a test, the plan of the query of a page of titles,
// with the reading of a whole table and sorting made as dear as they can be:
// an index the query can be read from is in it.
func (s *Store) ExplainTitles(ctx context.Context, f TitleFilter, o TitleOrder, first int, after string) (string, error) {
	q, err := s.titleQueryOf(ctx, f, o)
	if err != nil {
		return "", err
	}
	if err := q.after(after); err != nil {
		return "", err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := q.readGaps(ctx, tx, false); err != nil {
		return "", err
	}
	for _, off := range []string{"enable_seqscan", "enable_bitmapscan", "enable_sort"} {
		if _, err := tx.Exec(ctx, "SET LOCAL "+off+" = off"); err != nil {
			return "", err
		}
	}
	rows, err := tx.Query(ctx, "EXPLAIN (COSTS OFF) "+q.pageSQL(first+1, false), q.args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return "", err
		}
		plan.WriteString(line + "\n")
	}
	return plan.String(), rows.Err()
}

// NoJIT is, for a test, what a view of the list does to its transaction.
var NoJIT = noJIT

// SetClock has, for a test, the time now be the one that says which day it is.
func (s *Store) SetClock(now func() time.Time) { s.clock = now }

// SetStyledLockWaits makes,for a test, migration 053 wait for each lock no
// longer than timeout, attempts times, pause apart; it answers what sets them
// back.
func SetStyledLockWaits(timeout string, attempts int, pause time.Duration) func() {
	t, a, p := styledLockTimeout, styledAttempts, styledPause
	styledLockTimeout, styledAttempts, styledPause = timeout, attempts, pause
	return func() { styledLockTimeout, styledAttempts, styledPause = t, a, p }
}
