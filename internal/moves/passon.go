package moves

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The finished titles a storage passes on by itself (change L.C31 of the specification).
// They are not ordered all at once: where nothing that is ordered can go, the next one
// is found, asked whether it is finished, and ordered, and goes as any other does.
// Whatever is not known has it ordered later, or not at all.

const (
	// mostWait is how many moves the field has ordered may wait at any time, and
	// mostForRoom how many of them for room: behind those no title is ordered that
	// doesn't fit, and smaller ones go on.
	mostWait    = 20
	mostForRoom = 10
	// mostAsked is how many titles are asked at a time whether they are finished, and
	// atOnce how many are found with one query.
	mostAsked = 200
	atOnce    = 50
	// Where nothing is to go, the titles are left alone for restLeast, then for as long
	// as nothing was written that could have finished one (store.GoingPrint), and for
	// restMost at most: some are finished by the time alone.
	restLeast = 5 * time.Minute
	restMost  = time.Hour
	// A title that is not finished, or doesn't fit, is asked again after notYetLeast,
	// each time twice as long, notYetMost at most, and noRoomMost where it doesn't fit.
	notYetLeast = time.Hour
	notYetMost  = 6 * time.Hour
	noRoomMost  = 24 * time.Hour
	// passFor is after how long a pass orders no more: what is done at the beginning of
	// one has its turn.
	passFor = 10 * time.Minute
)

// errTooLarge is of a title that doesn't fit, and may not wait for room.
var errTooLarge = errors.New("there is no room for it")

// rest is that nothing was to go from a storage to the one of the id to when it was asked
// at asked, with the catalog as print tells it. At wake the first of those left alone has
// its turn again, the zero time for none.
type rest struct {
	to                 string
	asked, until, wake time.Time
	print              string
}

// later is until when a title is left alone, and how long that is.
type later struct {
	until time.Time
	wait  time.Duration
}

// goesTo is the storage the finished titles of the storage from go to, nil for none.
func (s *Service) goesTo(from *storage.Disk) *storage.Disk {
	if !from.PassesOn() {
		return nil
	}
	return s.set.Named(from.FinishedTo)
}

// passDue reports whether some storage may have a title to pass on: once the titles were
// looked for on all storages that are there (search), and unless there was none a moment
// ago. While every storage's finished titles stay it asks nothing.
func (s *Service) passDue(ctx context.Context) (bool, error) {
	due := false
	s.passing = s.passing[:0]
	for _, from := range s.set.All() {
		to := s.goesTo(from)
		if to == nil || s.searched.IsZero() || from.Connected() != nil || to.Connected() != nil ||
			!slices.Contains(s.searchedOn, from.ID) || !slices.Contains(s.searchedOn, to.ID) {
			continue
		}
		r, now := s.resting[from.ID], s.now()
		if r != nil && r.to == to.ID {
			if now.Before(r.until) {
				continue
			}
			if now.Sub(r.asked) < restMost && (r.wake.IsZero() || now.Before(r.wake)) {
				print, err := s.st.GoingPrint(ctx)
				if err != nil {
					return false, err
				}
				if print == r.print {
					r.until = now.Add(restLeast)
					continue
				}
			}
			delete(s.resting, from.ID)
		}
		s.passing = append(s.passing, from.ID)
		due = true
	}
	return due, nil
}

// restAll has the storages that are due be left alone for restLeast: it is not the hour.
func (s *Service) restAll() {
	for _, id := range s.passing {
		if from := s.set.ByID(id); from != nil && s.goesTo(from) != nil {
			s.resting[id] = &rest{to: s.goesTo(from).ID, until: s.now().Add(restLeast)}
		}
	}
}

// passOn orders the next title of a storage that is due, and answers whether there was
// one.
func (s *Service) passOn(ctx context.Context, set library.Settings) (bool, error) {
	if time.Since(s.began) >= passFor {
		return false, nil
	}
	open, err := s.st.MovesIn(ctx, store.MoveWaiting, store.MoveCopying, store.MoveChecking)
	if err != nil {
		return false, err
	}
	n, forRoom := 0, 0
	held := map[string]bool{} // the storages whose titles all wait for the same
	for _, m := range open {
		if m.By != store.ByField {
			continue
		}
		n++
		switch m.Reason {
		case store.MoveForRoom:
			forRoom++
		case store.MoveForStorage, store.MoveForNotMounted:
			held[m.From] = true
		}
	}
	if n+2 > mostWait { // an episode may take its series with it
		return false, nil
	}
	for _, id := range s.passing {
		from := s.set.ByID(id)
		if from == nil || held[id] {
			continue
		}
		if to := s.goesTo(from); to != nil {
			if ordered, err := s.passFrom(ctx, set, from, to, forRoom < mostForRoom); err != nil || ordered {
				return ordered, err
			}
		}
	}
	return false, nil
}

// passFrom orders the next finished title of the storage from to the storage to; one
// that doesn't fit there only where mayWait says that it may wait for room.
func (s *Service) passFrom(ctx context.Context, set library.Settings, from, to *storage.Disk, mayWait bool) (bool, error) {
	if some, err := s.st.StepsWait(ctx, to.ID, to.IsFirst(), store.MoveForRoom); err != nil || some && !mayWait {
		return false, err
	}
	// Read before the titles are: what is written meanwhile makes it another.
	print, err := s.st.GoingPrint(ctx)
	if err != nil {
		return false, err
	}
	for asked := 0; asked < mostAsked; {
		var but []string
		for id, l := range s.notYet {
			if now := s.now(); now.Before(l.until) {
				but = append(but, id)
			} else if now.Sub(l.until) > noRoomMost {
				delete(s.notYet, id)
			}
		}
		all, err := s.st.NextToGo(ctx, from.Key(), but, atOnce)
		if err != nil {
			return false, err
		}
		if len(all) == 0 {
			now := s.now()
			r := &rest{to: to.ID, asked: now, until: now.Add(restLeast), print: print}
			for _, l := range s.notYet {
				if l.until.After(now) && (r.wake.IsZero() || l.until.Before(r.wake)) {
					r.wake = l.until
				}
			}
			s.resting[from.ID] = r
			return false, nil
		}
		large := 0
		for _, id := range all {
			asked++
			orders, err := s.toGo(ctx, set, id, from, to, mayWait)
			if stop := errors.Join(ctx.Err(), dblock.Lost(ctx)); stop != nil {
				return false, stop
			} else if away := library.StorageAway(err); away != nil && (away.Storage == from.Name || away.Storage == to.Name) {
				return false, nil
			} else if away == nil && unanswered(err) {
				return false, err
			}
			if errors.Is(err, errTooLarge) {
				large++
				s.notNow(id, noRoomMost)
				continue
			}
			if err != nil || len(orders) == 0 { // of a file that can't be read nothing is known
				s.notNow(id, notYetMost)
				continue
			}
			s.at("ordering")
			out, err := s.st.OrderMovesAs(ctx, store.ByField, to.ID, orders, "")
			var no *storage.Refused
			if errors.Is(err, store.ErrNoStorage) || errors.As(err, &no) { // the field was changed a moment ago
				return false, nil
			} else if err != nil {
				return false, err
			}
			if len(out) == 0 { // somebody else ordered it a moment ago
				s.notNow(id, notYetMost)
				continue
			}
			return true, nil
		}
		if large == atOnce { // those behind them have their turn after a rest
			s.resting[from.ID] = &rest{to: to.ID, until: s.now().Add(restLeast)}
			return false, nil
		}
	}
	return false, nil
}

// toGo is the order of the title id, which lies on the storage from, to the storage to,
// with that of its series' own folder where that is to go too; none while the title is not
// finished, and errTooLarge where it doesn't fit and may not wait for room, which is asked
// first. One that has no whole version, or no folder in the library, is ordered: it stays,
// and is listed with why.
func (s *Service) toGo(ctx context.Context, set library.Settings, id string, from, to *storage.Disk, mayWait bool) ([]store.MoveOrder, error) {
	q := s.st.Pool()
	t, err := s.alone(ctx, id)
	var unplaced *library.Unplaced
	if errors.As(err, &unplaced) {
		return []store.MoveOrder{{ItemID: id, From: from.ID}}, nil
	} else if errors.Is(err, library.ErrNoItem) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if s.set.ByID(t.pl.Storage) != from {
		return nil, nil
	}
	if !mayWait {
		if !s.takes(to.ID, t.bytes) {
			return nil, errTooLarge
		}
		if fits, err := s.st.MoveFits(ctx, id, to.ID, t.bytes, (&run{to: to}).fits(t.bytes)); err != nil {
			return nil, err
		} else if !fits {
			return nil, errTooLarge
		}
	}
	finished := func(t title) (bool, error) {
		waits, err := library.Finished(ctx, q, set, t.pl, append([]string{t.pl.ID}, t.covered...), s.now())
		if err != nil || waits != "" {
			return waits == store.StaysFileGone, err
		}
		in, err := library.OriginalInTrash(ctx, q, t.pl.ID)
		return !in, err
	}
	if is, err := finished(t); err != nil || !is {
		return nil, err
	}
	orders := []store.MoveOrder{s.orderOf(t, from.ID)}
	if t.pl.SeriesID == "" {
		return orders, nil
	}
	above, err := s.alone(ctx, t.pl.SeriesID)
	if err != nil {
		return nil, err
	}
	if s.set.ByID(above.pl.Storage) == from {
		if is, err := finished(above); err != nil {
			return nil, err
		} else if is {
			orders = append([]store.MoveOrder{s.orderOf(above, from.ID)}, orders...)
		}
	}
	return orders, nil
}

// notNow has the title id be left alone for a while, most at the longest.
func (s *Service) notNow(id string, most time.Duration) {
	wait := min(max(2*s.notYet[id].wait, notYetLeast), most)
	s.notYet[id] = later{s.now().Add(wait), wait}
}
