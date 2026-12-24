package library

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/config"
)

// WorkTreeEvery is how often a volume of the work folder is looked at again
// while its folders could not be made, and WorkTreeAnswer how long a look
// waits for the disk and the database before the service goes on without it.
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
	// Looking is called before the volume of root is asked; nil outside the
	// tests.
	Looking       func(root string)
	every, answer time.Duration
	// running counts its goroutines, for a test to wait until they have ended
	running sync.WaitGroup
}

// NewWorkTree keeps the work folder of cfg.
func NewWorkTree(pool *pgxpool.Pool, cfg config.Config) *WorkTree {
	return &WorkTree{pool: pool, cfg: cfg, every: WorkTreeEvery, answer: WorkTreeAnswer}
}

// Start makes what may be made of the work folder, and returns once that is
// done, or a look took too long. Each volume of it (workVolumes) is looked at
// by itself, so that one that does not answer holds up no other. Where not
// every folder of one is there, it is looked at again, until they are or ctx
// ends; a volume that does not answer is not asked again until it has.
func (w *WorkTree) Start(ctx context.Context) {
	var first sync.WaitGroup
	for _, v := range workVolumes(w.cfg) {
		first.Add(1)
		goOn := sync.OnceFunc(first.Done)
		w.running.Add(1)
		go func() {
			defer w.running.Done()
			defer goOn()
			said := ""
			for !w.look(ctx, v, &said, goOn) {
				goOn()
				select {
				case <-ctx.Done():
					return
				case <-time.After(w.every):
				}
			}
		}()
	}
	first.Wait()
}

// look makes what may be made of the volume v and reports whether nothing is
// left to do: the layout is not v2, or every folder is there. said is why it
// could not be, as last logged. silent is called where the disk does not
// answer in time; the look goes on until it does.
func (w *WorkTree) look(ctx context.Context, v workVolume, said *string, silent func()) (done bool) {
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
		w.say(v, said, "the catalog could not be read: "+err.Error())
		return false
	}
	made := make(chan error, 1)
	w.running.Add(1)
	go func() {
		defer w.running.Done()
		if w.Looking != nil {
			w.Looking(v.root)
		}
		err := joinOnce(v.ensure(inUse))
		w.looked(ctx, v, true)
		made <- err
	}()
	select {
	case err = <-made:
	case <-wait.Done():
		if ctx.Err() != nil {
			return true
		}
		w.say(v, said, fmt.Sprintf("disk: no answer within %s", w.answer))
		silent() // first: telling of it may wait for the database
		w.looked(ctx, v, false)
		select {
		case err = <-made:
			// again, as the word above may have been written after its own
			w.looked(ctx, v, true)
		case <-ctx.Done():
			return true
		}
	}
	if err != nil {
		w.say(v, said, strings.ReplaceAll(err.Error(), "\n", "; "))
		return false
	}
	if *said != "" {
		log.Printf("catalog: the library's work folder is there on %s", v.root)
	}
	return true
}

// looked tells of a look at v, where the arrivals folder is one of its own.
func (w *WorkTree) looked(ctx context.Context, v workVolume, answered bool) {
	if dir := w.cfg.Roots(true).Arrivals; w.Looked != nil && slices.Contains(v.dirs, dir) {
		w.Looked(ctx, dir, answered)
	}
}

// say logs why the folders of v could not be made, once while it lasts.
func (w *WorkTree) say(v workVolume, said *string, why string) {
	if why != *said {
		log.Printf("catalog: the library's work folder could not be made on %s: %s; it is tried again every %s",
			v.root, why, w.every)
		*said = why
	}
}
