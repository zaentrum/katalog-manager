package moves

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What ends a move and was not foreseen, a file that can't be read or a copy that can't
// be read back as it was written, may be over in a minute, or never: the move is tried
// again after each of tries, and then stays until it is ordered again. How often it
// failed one after another is known to this instance alone, and is forgotten with it.
var tries = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// failure is how often a move failed one after another, and until when it is left alone.
type failure struct {
	times int
	until time.Time
}

// unsure is the end of a switch of which it can't be told whether it was written.
type unsure struct{ err, asked error }

func (e *unsure) Error() string {
	return fmt.Sprintf("whether its switch was written is not known: %v; %v", e.err, e.asked)
}

// judged is err as the move of m ends with it: what was not foreseen becomes a wait for
// another try, or after the last of them the end of the tries. Whatever else a move ends
// with, a wait for anything else among it, has it begin to count anew. A catalog that
// does not answer says nothing of the title, and counts neither way.
func (s *Service) judged(m store.StorageMove, err error) error {
	var waits *held
	var stay *stays
	var no *over
	if err == nil || errors.As(err, &waits) || errors.As(err, &stay) || errors.As(err, &no) || library.StorageAway(err) != nil {
		s.forget(m.ID)
		return err
	}
	f := s.failed[m.ID]
	if !unanswered(err) {
		f.times++
	}
	if f.times > len(s.tries) {
		s.forget(m.ID)
		return &stays{store.StaysFailed, fmt.Sprintf("it was tried %d times: %v", f.times, err), pathOf(err)}
	}
	var wait time.Duration
	if len(s.tries) > 0 {
		wait = s.tries[max(f.times-1, 0)]
	}
	f.until = s.now().Add(wait)
	s.failed[m.ID] = f
	s.say(m.ID, fmt.Sprintf("the move of title %s to %s is tried again: %v", m.ItemID, m.ToName, err))
	return &held{store.MoveForRetry, true}
}

// forget has what is said and counted of the move id begin anew.
func (s *Service) forget(id string) {
	delete(s.failed, id)
	s.say(id, "")
}

// rests reports whether the move m, that failed, is left alone still. One that waits for
// something else since, or was ordered again, does not.
func (s *Service) rests(m store.StorageMove) bool {
	f, there := s.failed[m.ID]
	if there && m.State == store.MoveWaiting && m.Reason != store.MoveForRetry {
		s.forget(m.ID)
		return false
	}
	return there && s.now().Before(f.until)
}

// unanswered reports whether err is that the catalog did not answer, or gave up what it
// was asked, and none of a file.
func unanswered(err error) bool {
	var file *fs.PathError
	var link *os.LinkError
	if errors.As(err, &file) || errors.As(err, &link) {
		return false
	}
	var end *unsure
	if errors.As(err, &end) || store.HeldUp(err) || errors.Is(err, store.ErrBusy) {
		return true
	}
	var no *pgconn.PgError
	if errors.As(err, &no) { // no connection, no resources, given up, shut down, a system error
		return slices.ContainsFunc([]string{"08", "40", "53", "57", "58"}, func(class string) bool { return strings.HasPrefix(no.Code, class) })
	}
	var wire net.Error
	return errors.As(err, &wire) || pgconn.SafeToRetry(err) || pgconn.Timeout(err) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed)
}

// unread is err where it is that a file can't be read, which says nothing of what is in
// it; nil for any other.
func unread(err error) error {
	var broken *library.Broken
	if errors.As(err, &broken) && broken.Cause != nil {
		err = broken.Cause
	}
	var file *fs.PathError
	if errors.As(err, &file) && !library.NotThere(err) {
		return err
	}
	return nil
}

// pathOf is the path of the file, or the folder, err is of, "" for none.
func pathOf(err error) string {
	var file *fs.PathError
	var link *os.LinkError
	if errors.As(err, &file) {
		return file.Path
	} else if errors.As(err, &link) {
		return link.Old
	}
	return ""
}

// isGone reports whether err is that a file the record names is not there.
func isGone(err error) bool {
	var broken *library.Broken
	return errors.As(err, &broken) && broken.Cause != nil && library.NotThere(broken.Cause)
}
