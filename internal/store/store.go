// Package store is the Postgres data-access layer over the existing
// com_nalet_katalog_* tables and katalogservice_* views. ALL identifiers are
// lowercase (Postgres folded the CAP-generated DDL). See SPEC §1.
package store

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Store wraps a pgx connection pool.
type Store struct {
	pool *pgxpool.Pool
	// sources and covers are set once migrations 040 (a title's sources) and
	// 045 (an episode's holder) were seen in place, which what a title has on
	// disk reads (SizesOf, ItemFilter.HasOriginal); neither is undone under a
	// running service.
	sources, covers atomic.Bool
	// scans is set once migration 066 was seen in place (LibraryScansReady).
	scans atomic.Bool
	// watches is set once migration 068 was seen in place (LibraryWatchesReady).
	watches atomic.Bool
	// collections is set once migration 070 was seen in place
	// (CollectionsReady).
	collections atomic.Bool
	// filmSeries is set once migration 072 was seen in place with 070
	// (FilmSeriesReady).
	filmSeries atomic.Bool
	// sidecars is set once migration 071 was seen in place (SidecarFilesReady).
	sidecars atomic.Bool
	// titleFields is set once migration 076 was seen in place
	// (TitleFieldsReady).
	titleFields atomic.Bool
	// storages is set once migration 080 was seen in place (StoragesReady).
	storages atomic.Bool
	// episodeLists is set once migration 084 was seen in place
	// (EpisodeListsReady).
	episodeLists atomic.Bool
	// moves is set once migrations 085 and 087 were seen in place
	// (StorageMovesReady).
	moves atomic.Bool
	// matches is set once migration 090 was seen in place (MatchChecksReady).
	matches atomic.Bool
	// wholeMatches is the same for migration 092.
	wholeMatches atomic.Bool
	// described is the same for migration 093 (describedKnown).
	described atomic.Bool
	// answers is the same for migration 094.
	answers atomic.Bool
	// wrongCounts is the same for migration 095.
	wrongCounts atomic.Bool
	// clock is the time that says which day it is for the episodes a series
	// lacks (gapParts); nil: the system's. A test sets it.
	clock func() time.Time
}

// New opens a pool against the given DSN. The DSN may be a postgres:// URL or a
// libpq keyword string; user/password override when non-empty (mirrors the CAP
// SPRING_DATASOURCE_USERNAME/PASSWORD split). Each of configure changes the
// pool's configuration before it is opened, as a test that counts the queries
// does.
func New(ctx context.Context, dsn, user, password string, configure ...func(*pgxpool.Config)) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse dsn: %w", err)
	}
	for _, c := range configure {
		c(cfg)
	}
	if user != "" {
		cfg.ConnConfig.User = user
	}
	if password != "" {
		cfg.ConnConfig.Password = password
	}
	inUTC(cfg.ConnConfig.RuntimeParams)
	cfg.ConnConfig.OnNotice = new(warnings).noticed(cfg.ConnConfig.OnNotice)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping: %w", err)
	}
	return &Store{pool: pool}, nil
}

// inUTC puts every connection's session in UTC. Columns of a TIMESTAMP
// without a zone are read as UTC, and now() and a ::timestamptz are written
// into them in the session's zone. A parameter of the startup packet wins
// over the database's and the role's default and over one in the URL's
// options. Parameter names have no case in PostgreSQL, so any other spelling
// from the URL is dropped: which of two would win is left to chance.
func inUTC(params map[string]string) {
	for name := range params {
		if strings.EqualFold(name, "TimeZone") {
			delete(params, name)
		}
	}
	params["TimeZone"] = "UTC"
}

// Pool exposes the underlying pool for packages that need raw access
// (e.g. the REST layer's byte-range and ON CONFLICT statements).
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// Close releases the pool.
func (s *Store) Close() {
	if s.pool != nil {
		s.pool.Close()
	}
}

// Ping verifies connectivity (used by the readiness probe).
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
