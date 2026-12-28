package filenames

import (
	"context"
	"iter"
	"log"
	"sync"
)

// naming marks the context of a REST request that asked for names. The answer is
// named as it leaves, so nothing else is to name a file of it (asked).
type naming struct{}

// lacking are the titles said to have a file without a name.
var lacking sync.Map

// Turns are the titles a claim looks at to hand some out to a worker, each with
// its file. A worker that asks for names is handed none whose file has no name
// (Lacks): the whole claim would be answered as an error, and its titles be taken.
type Turns[T any] struct {
	// Seen is how many were looked at, and Lacking how many more lack a name.
	Seen, Lacking int
	// Err is why the titles could not be listed.
	Err error

	most int
	list func(limit int) ([]T, error)
	id   func(T) string
}

// NewTurns are the first titles of list, most of them, by their ids.
func NewTurns[T any](most int, id func(T) string, list func(limit int) ([]T, error)) *Turns[T] {
	return &Turns[T]{most: most, list: list, id: id}
}

// All are the titles, in their order. While some lack a name the list is asked for
// more, so that those behind them have their turn.
func (t *Turns[T]) All() iter.Seq[T] {
	return func(yield func(T) bool) {
		known := map[string]bool{}
		for limit := t.most; ; limit *= 2 {
			all, err := t.list(limit)
			if err != nil {
				t.Err = err
				return
			}
			before := t.Lacking
			for _, one := range all {
				if known[t.id(one)] {
					continue
				}
				if t.Seen == t.most {
					return
				}
				known[t.id(one)] = true
				t.Seen++
				if !yield(one) {
					return
				}
			}
			if t.Lacking == before || len(all) < limit {
				return
			}
		}
	}
}

// Lacks reports whether ctx is of a request that asks for names and the file at
// path, that of the title looked at, has none: it is passed over then, and said in
// the log once.
func (t *Turns[T]) Lacks(ctx context.Context, one T, path string) bool {
	n, _ := ctx.Value(naming{}).(*namer)
	if n == nil {
		return false
	}
	if _, err := n.path(path); err == nil {
		return false
	}
	t.Seen--
	t.Lacking++
	if _, said := lacking.LoadOrStore(t.id(one), true); !said {
		log.Printf("file names: %s is not handed out to who asks for names: its file has none", t.id(one))
	}
	return true
}
