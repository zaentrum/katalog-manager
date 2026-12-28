package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/names"
)

// Where this service has each volume mounted (L.C38), kept for the services that
// mount nothing and read the full paths of the records.

const (
	volumesTable = "com_nalet_katalog_volumes"
	volumesLock  = `SELECT pg_advisory_xact_lock(hashtext('katalog-volumes/' || current_schema()))`
)

// EnsureVolumes applies db/migrations/083_volumes.sql when it is missing.
func (s *Store) EnsureVolumes(ctx context.Context) error {
	return s.applyLocked(ctx, func(ctx context.Context, q querier) (ok bool, err error) {
		err = q.QueryRow(ctx, `SELECT to_regclass('`+volumesTable+`') IS NOT NULL`).Scan(&ok)
		return ok, err
	}, migrations.Volumes)
}

// VolumeMoved is a volume the catalog keeps at Kept, which this service has at
// Now, "" for one it has not mounted while another one lies at that place, in it
// or around it. Records are how many of the catalog's records name what lies at
// Kept: as an error it says that they would lead nowhere, or be of two volumes.
type VolumeMoved struct {
	Volume, Kept, Now string
	Records           int
}

func (e *VolumeMoved) Error() string {
	now := "is mounted at " + e.Now
	if e.Now == "" {
		now = "is not mounted, and another volume meets its place"
	}
	return fmt.Sprintf("the volume %s %s, and %d of the catalog's records name files at %s, where it was: mount it there again "+
		"(MEDIA_VOLUMES, LIBRARY_VOLUMES)", e.Volume, now, e.Records, e.Kept)
}

// ErrVolumesUnkept says that the volumes' table is not there, or that this role
// may not read or write it.
var ErrVolumesUnkept = errors.New("where the volumes are mounted can't be kept")

func volumesError(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && (pe.Code == "42P01" || pe.Code == "42501") {
		return fmt.Errorf("%w: %w", ErrVolumesUnkept, err)
	}
	return err
}

// KeepVolumes keeps where the volumes of places are mounted, a line each. That of
// a volume that is mounted no longer stays, as titles may lie there, and so does
// every other one the places don't contradict. A line contradicts them that has
// another place of the same volume, or a place that another volume lies at, in or
// around, as a path there would have two names. Where a record names what lies at
// its place, the places are refused (VolumeMoved) and nothing is written; else the
// line is put right, or deleted where its volume is not mounted, and answered.
// With write false it looks alone. Two services that start at once take turns.
func (s *Store) KeepVolumes(ctx context.Context, places map[string]string, write bool) (right []VolumeMoved, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, volumesLock); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT name, place FROM `+volumesTable)
		if err != nil {
			return volumesError(err)
		}
		kept := map[string]string{}
		var name, place string
		if _, err := pgx.ForEachRow(rows, []any{&name, &place}, func() error { kept[name] = place; return nil }); err != nil {
			return volumesError(err)
		}
		for _, volume := range slices.Sorted(maps.Keys(kept)) {
			now, mounted := places[volume]
			if mounted && now == kept[volume] || !mounted && !meets(places, kept[volume]) {
				continue
			}
			moved := VolumeMoved{Volume: volume, Kept: kept[volume], Now: now}
			if moved.Records, err = recordsUnder(ctx, tx, moved.Kept); err != nil {
				return fmt.Errorf("the volume %s was at %s, and whether a record names files there can't be told: %w", volume, moved.Kept, err)
			}
			if moved.Records > 0 {
				return &moved
			}
			right = append(right, moved)
		}
		if !write {
			return nil
		}
		for _, moved := range right { // all of them first: two may have changed places
			if _, err := tx.Exec(ctx, `DELETE FROM `+volumesTable+` WHERE name = $1`, moved.Volume); err != nil {
				return volumesError(err)
			}
			delete(kept, moved.Volume)
		}
		for _, volume := range slices.Sorted(maps.Keys(places)) {
			if _, ok := kept[volume]; ok {
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO `+volumesTable+` (name, place) VALUES ($1, $2)`, volume, places[volume]); err != nil {
				return volumesError(err)
			}
		}
		return nil
	})
	if err != nil || !write {
		return nil, err
	}
	return right, nil
}

// meets reports whether one of places is place, lies in it or holds it.
func meets(places map[string]string, place string) bool {
	for _, at := range places {
		_, in := names.Within(at, place)
		_, holds := names.Within(place, at)
		if in || holds {
			return true
		}
	}
	return false
}
