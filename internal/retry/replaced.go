package retry

import (
	"context"
	"errors"
	"fmt"
	"strings"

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

// asReplaced is how the analysis of a title's new file is sent: not marked as
// a retry, so that the analyzer runs every step that waits.
var asReplaced = send{mark: "reencode", what: "the analysis of the new file"}

// AnalyzeReplaced has the analyzer read anew the file the movie or episode id
// was given in place of another: its analysis steps wait for the analyzer,
// which is told (enriched). The analyzer tells the transcoder once it is done,
// which passes over a transcode that is finished, as the packager does a
// package.
//
// With encode, the title is encoded again too, as ReencodeItem encodes one: its
// transcode and package wait for their workers afresh before the analyzer is
// told, unless one of them runs or waits for its worker (busy), and the answer
// says what came of it. Without an event bus nothing is sent: the analysis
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
	var why string
	var resetErr error
	if encode {
		res.Titles = 1
		_, why, resetErr = s.reset(ctx, id, replacedSet)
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
	if !encode || resetErr != nil {
		return res, said, resetErr
	}
	switch {
	case why != "":
		res.Busy, res.Message = 1, why
	case len(notSent) > 0:
		res.NotSent = 1
		res.Message = "it is encoded again once the analyzer has read the new file"
	default:
		res.Reencoded = 1
		res.Message = "encoding it again: the analyzer reads the new file first, its transcode and package follow; " +
			"the current package plays until the new one is ready"
	}
	return res, said, nil
}

// claimAnalysis has every analysis step of the title wait for the analyzer
// afresh, its trigger noted as sent, and returns them: those every title runs
// are added where it has none, so that an event that comes to nothing is one
// the reaper sees.
func (s *Service) claimAnalysis(ctx context.Context, itemID, typ string) ([]claimed, error) {
	if _, err := s.st.Pool().Exec(ctx, `INSERT INTO `+tbl+` (id, createdat, modifiedat, item_id, step, status, attempts)
		SELECT gen_random_uuid()::varchar, now(), now(), $1, st, 'pending', 0 FROM unnest($2::text[]) AS st
		ON CONFLICT (item_id, step) DO NOTHING`, itemID, processing.EveryAnalysisSteps); err != nil {
		return nil, fmt.Errorf("add the analysis steps: %w", err)
	}
	return s.claim(ctx, `UPDATE `+tbl+` s SET status = 'pending', startedat = NULL, finishedat = NULL, error = NULL,
			modifiedat = now(), failures = 0, nextretryat = NULL, dispatchedat = now()
		WHERE s.item_id = $1 AND s.step = ANY($2::text[])
		RETURNING s.id, s.item_id, s.step, s.status, $3::text`, itemID, processing.AnalyzerSteps, typ)
}
