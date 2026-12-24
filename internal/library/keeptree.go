package library

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/config"
)

// WorkTreeEvery is how often the work folder is looked at again while it could
// not be made, and WorkTreeAnswer how long a look waits for the disk and the
// database before the service goes on without it.
var (
	WorkTreeEvery  = 15 * time.Second
	WorkTreeAnswer = 10 * time.Second
)

// WorkTree makes the v2 layout's work folder (EnsureWorkTree) at the service's
// start, and, where a volume or the database was away then, once it is back.
type WorkTree struct {
	pool *pgxpool.Pool
	cfg  config.Config
	// Looked is told of each look at the disk the arrivals folder, at dir;
	// answered false: the disk did not answer in time. nil: nobody is.
	Looked func(ctx context.Context, dir string, answered bool)
	// Looking is called before the disk is asked; nil outside the tests.
	Looking       func()
	every, answer time.Duration
	said          string
}

// NewWorkTree keeps the work folder of cfg.
func NewWorkTree(pool *pgxpool.Pool, cfg config.Config) *WorkTree {
	return &WorkTree{pool: pool, cfg: cfg, every: WorkTreeEvery, answer: WorkTreeAnswer}
}

// Start makes what may be made of the work folder, and returns once that is
// done, or a look at it took too long. Where not every folder is there then,
// it looks again, until they are or ctx ends.
func (w *WorkTree) Start(ctx context.Context) {
	first := make(chan struct{})
	goOn := sync.OnceFunc(func() { close(first) })
	go func() {
		defer goOn()
		for !w.look(ctx, goOn) {
			goOn()
			select {
			case <-ctx.Done():
				return
			case <-time.After(w.every):
			}
		}
	}()
	<-first
}

// look makes what may be made and reports whether nothing is left to do: the
// layout is not v2, or every folder is there. silent is called where the disk
// does not answer in time; the look goes on until it does.
func (w *WorkTree) look(ctx context.Context, silent func()) (done bool) {
	// one wait for all of it, the database's answers and the disk's
	wait, stop := context.WithTimeout(ctx, w.answer)
	defer stop()
	set, err := ReadSettings(wait, w.pool)
	if err == nil && !set.V2() {
		return true
	}
	var inUse bool
	if err == nil {
		inUse, err = InUse(wait, w.pool)
	}
	// Without the database's word nothing is made: a catalog in use must not
	// be taken for a new one.
	if err != nil {
		w.say("the catalog could not be read: " + err.Error())
		return false
	}
	dir := w.cfg.Roots(true).Arrivals
	made := make(chan error, 1)
	go func() {
		if w.Looking != nil {
			w.Looking()
		}
		err := EnsureWorkTree(w.cfg, inUse)
		w.looked(ctx, dir, true)
		made <- err
	}()
	select {
	case err = <-made:
	case <-wait.Done():
		if ctx.Err() != nil {
			return true
		}
		w.say(fmt.Sprintf("disk: no answer within %s", w.answer))
		silent() // first: telling of it may wait for the database
		w.looked(ctx, dir, false)
		select {
		case err = <-made:
			// again, as the word above may have been written after its own
			w.looked(ctx, dir, true)
		case <-ctx.Done():
			return true
		}
	}
	if err != nil {
		w.say(strings.ReplaceAll(err.Error(), "\n", "; "))
		return false
	}
	if w.said != "" {
		log.Printf("catalog: the library's work folder %s is there", w.cfg.Roots(true).Work)
	}
	return true
}

func (w *WorkTree) looked(ctx context.Context, dir string, answered bool) {
	if w.Looked != nil {
		w.Looked(ctx, dir, answered)
	}
}

// say logs why the work folder could not be made, once while it lasts.
func (w *WorkTree) say(why string) {
	if why != w.said {
		log.Printf("catalog: the library's work folder %s could not be made: %s; it is tried again every %s",
			w.cfg.Roots(true).Work, why, w.every)
		w.said = why
	}
}
