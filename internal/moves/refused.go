package moves

import (
	"fmt"
	"time"
)

// A storage may say that it has room and refuse what is written all the same, as a share
// with a limit does. A copy that is begun there for each title that waits would be for
// nothing, a hundred times an hour. So it is remembered of the storage: how much it had
// taken when it refused. For a while, longer each time it refuses again (tries), only a
// title that needs no more than that goes there; then one title is tried. It is known to
// this instance alone, and is forgotten with it.

// mostRefused is how many copies a storage that goes on refusing may refuse in a day: as
// many as there are tries in one, with an hour between them in the end.
const mostRefused = 27

// refusal is what is known of a storage that refused a write.
type refusal struct {
	took  int64       // how much it took of a title, less what went there since
	doubt bool        // it refused less than that too: nothing is said to fit any more
	times []time.Time // when it refused, one after another, the last mostRefused
	until time.Time   // until when only what fits took goes there
}

// takes reports whether a title of needs bytes may go to the storage id now.
func (s *Service) takes(id string, needs int64) bool {
	no := s.refused[id]
	if no == nil {
		return true
	}
	now := s.now()
	if len(no.times) == mostRefused && now.Sub(no.times[0]) < 24*time.Hour {
		return false
	}
	return needs <= no.took || !now.Before(no.until)
}

// wrote notes how the copy of r ended with err: refused, or with its title on the new
// storage, which then takes at least as much as it had said to.
func (s *Service) wrote(r *run, err error) {
	id := r.to.ID
	no := s.refused[id]
	switch {
	case err != nil && r.refused:
		if no == nil {
			no = &refusal{}
			s.refused[id] = no
		}
		now := s.now()
		no.doubt = no.doubt || now.Before(no.until)
		if no.took = r.m.Copied - r.open; no.doubt {
			no.took = 0
		}
		no.times = append(no.times[max(len(no.times)-mostRefused+1, 0):], now)
		no.until = now
		if len(s.tries) > 0 {
			no.until = now.Add(s.tries[min(len(no.times), len(s.tries))-1])
		}
		s.say("refused "+id, fmt.Sprintf("%s says that it has room, and refuses what is written: titles wait for room there", r.to.Name))
	case err == nil && no != nil && r.m.Bytes > no.took:
		delete(s.refused, id)
		s.say("refused "+id, "")
	case err == nil && no != nil:
		no.took -= r.m.Bytes
	}
}
