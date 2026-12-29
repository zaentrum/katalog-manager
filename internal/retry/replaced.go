package retry

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/processing"
)

// replacedSet is what a title given another file does to its transcode and
// package when it is encoded again: as reencodeSet, but neither is noted as
// sent, as the analyzer reads the new file first and tells the transcoder once
// it is done: the reaper would take the transcode for lost while the analysis
// waits or runs.
const replacedSet = `status = 'pending', startedat = NULL, finishedat = NULL, error = NULL, modifiedat = now(),
	failures = 0, nextretryat = NULL, dispatchedat = NULL`

// The transcode a replace leaves waiting unsent does not wait for the analysis
// to succeed: it is sent when the analyzer gives up on the title
// (SendWaitingTranscode), and by the sweep once the analysis is over for good
// (sendPassedOver). Either claims it in one statement, noting it as sent, so
// it is sent once.

// claimedColumns are what a claim of a step s returns (claimed) that changes
// neither its status nor its retry: what it returns is what was before it.
const claimedColumns = `s.id, s.item_id, s.step, s.status,
	COALESCE((SELECT i.type FROM com_nalet_katalog_items i WHERE i.id = s.item_id), ''), s.nextretryat`

// SendWaitingTranscode sends the transcoder the title's transcode where it
// waits unsent, as a replace leaves it for the analyzer to send, and says
// whether there was one. Without an event bus or migration 033 nothing is
// sent.
func (s *Service) SendWaitingTranscode(ctx context.Context, itemID string) (bool, error) {
	if s.unavailable(ctx) != "" {
		return false, nil
	}
	// A caller that stops waiting leaves no transcode claimed and unsent.
	ctx = context.WithoutCancel(ctx)
	rows, err := s.claim(ctx, `UPDATE `+tbl+` s SET dispatchedat = now(), modifiedat = now()
		WHERE s.item_id = $1 AND s.step = 'transcode' AND s.status = 'pending' AND s.dispatchedat IS NULL`+
		s.withOriginal(ctx)+notDiscImage+`
		RETURNING `+claimedColumns, itemID)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	_, _, _, err = s.dispatch(ctx, rows, s.automatic(), asReencode)
	return true, err
}

// sendPassedOver sends the transcodes a replace left for the analyzer whose
// analysis is over without the analyzer having said so, its runs taken for
// dead: a transcode and a package both waiting unsent, no analysis step of the
// title waiting, running or to be retried, and one failed for silence (reap).
// An analyzer that reports its failures tells the transcoder itself. It
// returns how many it sent.
func (s *Service) sendPassedOver(ctx context.Context) (int, error) {
	rows, err := s.claim(ctx, `WITH passed AS (
			SELECT s.id FROM `+tbl+` s
			WHERE s.step = 'transcode' AND s.status = 'pending' AND s.dispatchedat IS NULL
			  AND EXISTS (SELECT 1 FROM `+tbl+` p WHERE p.item_id = s.item_id AND p.step = 'package'
				AND p.status = 'pending' AND p.dispatchedat IS NULL)
			  AND EXISTS (SELECT 1 FROM `+tbl+` a WHERE a.item_id = s.item_id AND a.step = ANY($2::text[])
				AND a.status = 'failed' AND a.lasterror LIKE 'timed out: %')
			  AND NOT EXISTS (SELECT 1 FROM `+tbl+` a WHERE a.item_id = s.item_id AND a.step = ANY($2::text[])
				AND (a.status IN ('pending', 'in_progress') OR a.nextretryat IS NOT NULL))
			  AND EXISTS (SELECT 1 FROM com_nalet_katalog_items i WHERE i.id = s.item_id)`+s.withOriginal(ctx)+notDiscImage+`
			ORDER BY s.item_id
			LIMIT $1
			FOR UPDATE OF s SKIP LOCKED)
		UPDATE `+tbl+` s SET dispatchedat = now(), modifiedat = now()
		FROM passed WHERE s.id = passed.id
		RETURNING `+claimedColumns, batch, processing.AnalyzerSteps)
	if err != nil {
		return 0, err
	}
	sent, _, _, _ := s.dispatch(ctx, rows, true, asReencode)
	return sent, nil
}

// asReplaced is how the analysis of a title's new file is sent: not marked as
// a retry, so that the analyzer runs every step that waits.
var asReplaced = send{mark: "reencode", what: "the analysis of the new file"}

// finished reports whether a step needs no run.
func finished(status string) bool {
	return status == processing.StatusDone || status == processing.StatusNotApplicable || status == processing.StatusSkipped
}

// resetForNewFile has a replaced title's transcode and package wait for their
// workers afresh: when encode asks, and, whatever it asks, when the transcode
// is finished and the package is not (stale): the encode that waits for the
// packager is the old file's, which it would package as the new one's.
//
// why says what left them alone: as for a re-encode (busy), but a package that
// only waits, its transcode finished, is reset, as the packager passes over a
// handover whose transcode is not finished. waiting says that a step which has
// not begun left them alone: its run reads the new file.
func (s *Service) resetForNewFile(ctx context.Context, itemID string, encode bool) (stale bool, why string, waiting bool,
	err error) {
	_, why, err = s.resetUnless(ctx, itemID, replacedSet, nil, func(cur map[string]chainStep) string {
		tr, has := cur["transcode"]
		stale = has && finished(tr.status) && !finished(cur["package"].status)
		if !encode && !stale {
			return "nothing to encode again"
		}
		for _, step := range chain {
			c, ok := cur[step]
			if !ok || !c.within {
				continue
			}
			switch c.status {
			case processing.StatusInProgress:
				return s.busy(map[string]chainStep{step: c})
			case processing.StatusPending:
				if step == "package" && (!has || finished(tr.status) || !c.sent) {
					continue
				}
				since := "an unknown time"
				if c.since != nil {
					since = c.since.UTC().Format(time.RFC3339)
				}
				waiting = true
				return fmt.Sprintf("the new file is still waiting: %s has waited for its worker since %s; wait for it, or for "+
					"its timeout of %s", step, since, Label(s.pol.Timeout(step)))
			}
		}
		return ""
	})
	if !encode && !stale {
		why = ""
	}
	return stale, why, waiting, err
}

// AnalyzeReplaced has the analyzer read anew the file the movie or episode id
// was given in place of another: its analysis steps wait for the analyzer,
// which is told (enriched). The analyzer tells the transcoder once it is done,
// which passes over a transcode that is finished, as the packager does a
// package.
//
// With encode, the title is encoded again too: its transcode and package wait
// for their workers afresh before the analyzer is told, unless one of them
// runs or has yet to begin (busy), and the answer says what came of it. They do
// so without encode too where the encode made of the old file is not packaged
// yet (resetForNewFile). Without an event bus nothing is sent: the analysis
// waits, and with encode the answer is ReencodeItem's error.
//
// said is what became of the analysis.
func (s *Service) AnalyzeReplaced(ctx context.Context, id string, encode bool) (res graph.ReencodeResult, said string,
	err error) {
	res.ItemID = id
	if why := s.unavailable(ctx); why != "" {
		if encode {
			err = errors.New("cannot re-encode: " + why)
		}
		return res, "its analysis waits, unsent: " + why, err
	}
	var typ string
	if err := s.st.Pool().QueryRow(ctx, `SELECT type FROM com_nalet_katalog_items WHERE id = $1`, id).Scan(&typ); err != nil {
		return res, "its analysis waits, unsent: the title could not be read", err
	}
	typ = strings.ToLower(typ)
	// A caller that stops waiting leaves no step reset without its event.
	ctx = context.WithoutCancel(ctx)

	// The transcode and package first: an analysis that ends before they wait
	// again would find them done, and nothing would be encoded.
	stale, why, waiting, resetErr := s.resetForNewFile(ctx, id, encode)
	encodes := encode || (stale && why == "" && resetErr == nil)
	if encodes {
		res.Titles = 1
	}

	rows, err := s.claimAnalysis(ctx, id, typ)
	if err != nil {
		return res, "its analysis waits, unsent: " + err.Error(), errors.Join(resetErr, err)
	}
	_, _, notSent, first := s.dispatch(ctx, rows, s.automatic(), asReplaced)
	said = "the analyzer is told to read the new file (" + events.TopicEnriched + " sent)"
	if len(notSent) > 0 {
		again := "the sweep sends it again a backoff later"
		if !s.automatic() {
			again = "retry its analysis"
		}
		said = fmt.Sprintf("the analysis of the new file could not be sent (%v): its steps are failed, and %s", first, again)
	}
	if !encodes || resetErr != nil {
		return res, said, resetErr
	}
	switch {
	case why != "":
		res.Busy, res.Waiting, res.Message = 1, waiting, why
	case len(notSent) > 0:
		res.NotSent = 1
		res.Message = "it is encoded again once the analyzer has read the new file"
	default:
		res.Reencoded = 1
		res.Message = "encoding it again: the analyzer reads the new file first, its transcode and package follow; " +
			"the current package plays until the new one is ready"
	}
	if !encode {
		res.Message = "the encode made of the old file was not packaged yet: " + res.Message
	}
	return res, said, nil
}

// claimAnalysis has every analysis step of the title wait for the analyzer
// afresh, its trigger noted as sent, and returns them as they were before. The replace has added
// those every title runs and noted them as sent already.
func (s *Service) claimAnalysis(ctx context.Context, itemID, typ string) ([]claimed, error) {
	return s.claim(ctx, `WITH cur AS (
			SELECT s.id, s.status, s.nextretryat FROM `+tbl+` s
			WHERE s.item_id = $1 AND s.step = ANY($2::text[])
			FOR UPDATE)
		UPDATE `+tbl+` s SET status = 'pending', startedat = NULL, finishedat = NULL, error = NULL,
			modifiedat = now(), failures = 0, nextretryat = NULL, dispatchedat = now(), runid = NULL
		FROM cur WHERE s.id = cur.id
		RETURNING s.id, s.item_id, s.step, cur.status, $3::text, cur.nextretryat`, itemID, processing.AnalyzerSteps, typ)
}
