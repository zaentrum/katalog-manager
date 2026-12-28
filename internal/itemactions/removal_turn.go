package itemactions

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
)

// The turns of the removals that delete files: their items go one at a time,
// whichever removal's and whichever instance's, and none waits for its turn
// without end.

// turnWait is how long a removal waits for its turn, and turnTries how often it
// does so once items of it are gone.
const (
	turnWait  = 5 * time.Second
	turnTries = 6
)

// othersDelete is why a removal has no turn.
const othersDelete = "another removal is deleting files, try again"

// turnWaits is turnWait, or what the service has for it.
func (s *Service) turnWaits() time.Duration {
	if s.turnWait > 0 {
		return s.turnWait
	}
	return turnWait
}

// takePlace takes a place for a removal that deletes files, which has it until
// leave. There are half as many as the pool has connections: each holds one,
// also while it waits for its turn, and the others are left for whatever else
// the service is asked. Who waits for a place holds none.
func (s *Service) takePlace(ctx context.Context) (leave func(), err error) {
	s.placesSet.Do(func() {
		if s.places == nil {
			s.places = make(chan struct{}, max(1, s.st.Pool().Config().MaxConns/2))
		}
	})
	end := time.NewTimer(s.turnWaits())
	defer end.Stop()
	select {
	case s.places <- struct{}{}:
		return func() { <-s.places }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-end.C:
		return nil, graph.Refused(http.StatusConflict, codeItemBusy, "nothing was removed: %s", othersDelete)
	}
}

// takeTurn has tx, an item's transaction, hold the turn until it ends: each
// deletes its rows and then locks the tables of the catalog's files, for which
// two at once would wait for each other's rows. It comes before the item's lock.
// The first item is refused when it has waited once, nothing removed, and one
// after it when it has turnTries times.
func (r *removal) takeTurn(ctx context.Context, tx pgx.Tx) error {
	tries := 1
	if r.res.ItemsRemoved > 0 {
		tries = turnTries
	}
	for try := 1; ; try++ {
		err := r.waitForTurn(ctx, tx)
		switch {
		case !library.LockTaken(err):
			return err
		case try == tries:
			return &heldUp{codeItemBusy, othersDelete}
		}
	}
}

func (r *removal) waitForTurn(ctx context.Context, tx pgx.Tx) error {
	each, err := tx.Begin(ctx) // a wait that ran out ends this alone
	if err != nil {
		return err
	}
	defer func() { _ = each.Rollback(context.WithoutCancel(ctx)) }()
	for _, sql := range []string{
		fmt.Sprintf(`SET LOCAL lock_timeout = %d`, max(1, r.s.turnWaits().Milliseconds())),
		`SELECT pg_advisory_xact_lock(hashtext('katalog-removed-files/' || current_schema()))`,
		`SET LOCAL lock_timeout TO DEFAULT`, // what comes after waits as it did
	} {
		if _, err := each.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return each.Commit(ctx)
}

// left is an error when the removal's caller has gone and nothing was removed
// yet. Once an item is gone, the removal runs to its end.
func (r *removal) left() error {
	if r.res.ItemsRemoved == 0 && r.caller.Err() != nil {
		return &heldUp{codeItemBusy, "whoever asked for it has gone"}
	}
	return nil
}

// begin notes that what lies on disk of f begins to go, and refuses the first
// of it when the caller has gone (left). It is asked before each file and each
// folder of it, and refuses each while its storage is away (steady).
func (r *removal) begin(f *footprint) error {
	if err := r.steady(context.Background()); err != nil {
		return err
	}
	if !f.begun {
		if err := r.left(); err != nil {
			return err
		}
	}
	f.begun = true
	return nil
}
