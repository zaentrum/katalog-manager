package extras

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Send sends the trigger of each extra of ids that waits to be sent and is
// due (all that are, with ids nil): it is queued, its trigger noted as sent,
// and catalog.extra.queued goes, keyed by the extra. The trigger of an extra
// that failed before is a retry (status and source "retry"); any other's is
// "queued", from source (its own way in when source is ""). An extra whose
// trigger could not be sent is put back, pending, and sent again a backoff
// later. Without an event bus nothing is sent, and the extras wait. It
// returns the triggers sent and those that could not be.
func (s *Service) Send(ctx context.Context, ids []string, source string) (sent, notSent int, err error) {
	if (ids != nil && len(ids) == 0) || !s.bus() {
		return 0, 0, nil
	}
	for {
		claimed, err := s.st.ClaimDueExtrasOf(ctx, library.PathsOf(s.cfg).TitleThere(ctx, "x.item_id"), ids, batch)
		if errors.Is(err, store.ErrNoExtras) {
			return sent, notSent, nil
		}
		if err != nil {
			return sent, notSent, fmt.Errorf("claim the extras to send: %w", err)
		}
		msgs := make([]events.ExtraMessage, len(claimed))
		for i, c := range claimed {
			ev := events.NewExtraEvent(c.ID, c.ItemID, c.Kind)
			switch {
			case c.Failures > 0:
				ev.Status, ev.Source = "retry", "retry"
			case source != "":
				ev.Source = source
			default:
				ev.Source = c.RegisteredBy
			}
			msgs[i] = events.ExtraMessage{Topic: events.TopicExtraQueued, Event: ev}
		}
		n, failed := s.publish(ctx, msgs)
		sent += n
		notSent += len(failed)
		if len(failed) > 0 {
			var first error
			var back []string
			for _, f := range failed {
				back = append(back, f.id)
				if first == nil {
					first = f.err
				}
			}
			if err := s.st.PutBackExtras(context.WithoutCancel(ctx), back, "its trigger could not be sent: "+first.Error(),
				s.pol.Backoff); err != nil {
				log.Printf("extras: %d extras whose trigger could not be sent could not be put back either: %v", len(back), err)
			}
		}
		if ids != nil || len(claimed) < batch || len(failed) > 0 || ctx.Err() != nil {
			return sent, notSent, ctx.Err()
		}
	}
}

type failedSend struct {
	id  string
	err error
}

// publish sends msgs, and says how many went and which did not.
func (s *Service) publish(ctx context.Context, msgs []events.ExtraMessage) (int, []failedSend) {
	if len(msgs) == 0 {
		return 0, nil
	}
	errs := s.pub.PublishExtras(ctx, msgs)
	sent := 0
	var failed []failedSend
	for i, err := range errs {
		if err != nil {
			failed = append(failed, failedSend{id: msgs[i].Event.ExtraID, err: err})
			continue
		}
		sent++
	}
	return sent, failed
}

// SendDue sends every extra due to be sent (Send): those taken in or
// packaged again whose trigger has not gone, and the retries due. The encoded
// ones whose packager could not run then are announced to it again.
func (s *Service) SendDue(ctx context.Context) (int, error) {
	n, _, err := s.Send(ctx, nil, "")
	if err != nil || !s.bus() {
		return n, err
	}
	again, err := s.announceDue(ctx)
	return n + again, err
}

// announceDue announces the encoded extras that were put back to wait for a
// packager that can run (store.ExtraSentBack) and are due, as Reap does. One
// whose trigger could not be sent is due again a backoff later. It returns the
// triggers sent.
func (s *Service) announceDue(ctx context.Context) (int, error) {
	sent := 0
	for {
		claimed, err := s.st.ClaimAnnouncedAgain(ctx, library.PathsOf(s.cfg).TitleThere(ctx, "x.item_id"), batch)
		if errors.Is(err, store.ErrNoExtras) {
			return sent, nil
		}
		if err != nil {
			return sent, fmt.Errorf("claim the encoded extras to announce again: %w", err)
		}
		msgs := make([]events.ExtraMessage, len(claimed))
		for i, c := range claimed {
			msgs[i] = announced(c)
		}
		n, failed := s.publish(ctx, msgs)
		sent += n
		if len(failed) > 0 {
			back := make([]string, len(failed))
			for i, f := range failed {
				back[i] = f.id
			}
			log.Printf("extras: %d encoded extras could not be announced again: %v", len(back), failed[0].err)
			if err := s.st.AnnounceLater(context.WithoutCancel(ctx), back, s.pol.Backoff); err != nil {
				log.Printf("extras: %d encoded extras whose trigger could not be sent could not be put back either: %v", len(back), err)
			}
		}
		if len(claimed) < batch || len(failed) > 0 || ctx.Err() != nil {
			return sent, ctx.Err()
		}
	}
}

// announced is the trigger that has the transcoder announce the encoded extra c
// again: it is no retry, which would encode it once more.
func announced(c store.ClaimedExtra) events.ExtraMessage {
	ev := events.NewExtraEvent(c.ID, c.ItemID, c.Kind)
	ev.Source = "reaper"
	return events.ExtraMessage{Topic: events.TopicExtraQueued, Event: ev}
}

// Reap takes the extras stuck in their packaging for failed runs
// (store.ReapExtras, WaitTimeout and SilentTimeout): one waiting for a worker
// that none started, one whose worker has gone silent. A transcoded one with
// an attempt left stays transcoded, and the transcoder is sent a trigger that
// is no retry, which has it announce the transcode again, so a packager that
// missed it starts; any other with an attempt left is put back to pending, to
// be sent again a backoff later, which runs its chain again from the
// transcode; one without is failed. Without an event bus nothing is reaped.
// It returns how many it took.
func (s *Service) Reap(ctx context.Context) (int, error) {
	if !s.bus() {
		return 0, nil
	}
	t := store.ExtraTimeouts{Wait: WaitTimeout, Silent: SilentTimeout, WaitLabel: label(WaitTimeout), SilentLabel: label(SilentTimeout),
		Of: library.PathsOf(s.cfg).TitleSteady(ctx, "x.item_id")} // one whose storage was away is given time
	reaped := 0
	for {
		rs, err := s.st.ReapExtras(ctx, t, s.pol, batch)
		if errors.Is(err, store.ErrNoExtras) {
			return reaped, nil
		}
		if err != nil {
			return reaped, fmt.Errorf("reap the stuck extras: %w", err)
		}
		reaped += len(rs)
		var msgs []events.ExtraMessage
		for _, r := range rs {
			if r.Was == "transcoded" && r.State == "transcoded" {
				msgs = append(msgs, announced(r.ClaimedExtra))
			}
		}
		_, failed := s.publish(ctx, msgs)
		if len(failed) > 0 {
			var back []string
			for _, f := range failed {
				back = append(back, f.id)
			}
			if err := s.st.UnreapExtras(context.WithoutCancel(ctx), back, "its transcode could not be announced again: "+
				failed[0].err.Error()); err != nil {
				log.Printf("extras: %d transcoded extras whose trigger could not be sent could not be put back either: %v", len(back), err)
			}
		}
		// Those put back are due again at once: the next sweep takes them.
		if len(rs) < batch || len(failed) > 0 || ctx.Err() != nil {
			return reaped, ctx.Err()
		}
	}
}

// DeleteRemovedPackages deletes what the package store holds of the extras
// removed RemovedGrace ago or longer: the package, the packages it replaced
// and kept for their grace (<id>.old-<stamp>), and the transcoder's handoff
// left in the inbox (_inbox/extra-<id>/). With the library's v2 layout it
// deletes the extra's folder in its title's folder too, which its
// extra-removed event retired, and its entries in the work folder (the
// inbox's, the staging's). Each is deleted once; one that could not be is
// tried again an hour later. It needs no event bus, and returns how many
// extras' leftovers it deleted.
func (s *Service) DeleteRemovedPackages(ctx context.Context) (int, error) {
	v2, _, err := s.layout(ctx)
	if err != nil {
		return 0, fmt.Errorf("the library's settings: %w", err)
	}
	deleted := 0
	for {
		due, err := s.st.ClaimRemovedPackages(ctx, batch)
		if errors.Is(err, store.ErrNoExtras) {
			return deleted, nil
		}
		if err != nil {
			return deleted, fmt.Errorf("claim the removed extras' packages: %w", err)
		}
		var done, back []string
		var why string
		for _, p := range due {
			if err := s.deleteLeftovers(ctx, p, v2); err != nil {
				back = append(back, p.ID)
				if why == "" {
					why = err.Error()
				}
				log.Printf("extras: the package of removed extra %s could not be deleted: %v", p.ID, err)
				continue
			}
			done = append(done, p.ID)
		}
		bg := context.WithoutCancel(ctx)
		if err := s.st.RemovedPackagesDeleted(bg, done); err != nil {
			return deleted, err
		}
		if err := s.st.PutBackRemovedPackages(bg, back, "its package could not be deleted: "+why, time.Hour); err != nil {
			return deleted, err
		}
		deleted += len(done)
		if len(due) < batch || ctx.Err() != nil {
			return deleted, ctx.Err()
		}
	}
}

// deleteLeftovers deletes the package of the removed extra p, the ones it
// replaced and kept for their grace, and its handoff in the inbox, each only
// inside the package store; with the v2 layout (v2) its folder in the
// library's record and its entries in the work folder too. All of it lies on the
// storage of its title: while that is away nothing is deleted, and it stays owed.
func (s *Service) deleteLeftovers(ctx context.Context, p store.RemovedPackage, v2 bool) error {
	root := s.cfg.PackagesRoot
	dir := packageDir(root, p.ID)
	lib := library.PathsOf(s.cfg)
	own, err := lib.OfTitle(ctx, s.st.Pool(), p.ItemID)
	if err != nil {
		return err
	}
	if err := storage.There(ctx, own.Root); err != nil {
		return err
	}
	var targets []string
	if p.PackagePath != nil && filepath.Clean(*p.PackagePath) != dir {
		targets = append(targets, filepath.Clean(*p.PackagePath))
	}
	if own.StorageID() == "" { // the package store of before the library lies there
		targets = append(targets, dir, inboxDir(root, p.ID))
		olds, err := storage.Glob(dir + ".old-*")
		if library.StorageAway(err) != nil {
			return err
		}
		targets = append(targets, olds...)
	}
	if v2 {
		targets = append(targets, own.ExtraInboxDir(p.ID), own.ExtraStagingDir(p.ID))
	}
	for _, t := range targets {
		on := lib.Holding(t)
		record := v2 && s.recordedFolder(on, p.ID, t)
		work := v2 && library.Within(on.Work, t) && filepath.Base(t) == "extra-"+p.ID
		if !within(filepath.Join(root, "extras"), t) && !within(filepath.Join(root, "_inbox"), t) && !record && !work {
			continue // never anything outside the extras' part of the store, nor of the library
		}
		if err := storage.RemoveAll(t); err != nil {
			return err
		}
		if record {
			_ = storage.Remove(filepath.Dir(t)) // extras/, when it was the last
		}
	}
	// The shard folder goes when it is empty.
	if own.StorageID() != "" {
		return nil
	}
	if shard := filepath.Dir(dir); strings.HasPrefix(shard, filepath.Join(root, "extras")+string(filepath.Separator)) {
		_ = storage.Remove(shard)
	}
	return nil
}

// recordedFolder reports whether path is the folder of the extra id in the
// library's record: <movie or series>/extras/<id>.
func (s *Service) recordedFolder(lib library.Paths, id, path string) bool {
	path = filepath.Clean(path)
	if filepath.Base(path) != id || filepath.Base(filepath.Dir(path)) != "extras" {
		return false
	}
	return library.Within(lib.MoviesTop(), path) || library.Within(lib.SeriesTop(), path)
}
