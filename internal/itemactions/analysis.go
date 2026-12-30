package itemactions

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What a replace does with what the pipeline read of the title's old file.
//
// Only a replace starts it: a title's file is given it by replaceSource, so a
// file that was touched, renamed, moved or restored is none of this, and no
// scan looks for one. A file given that holds what the old one held — the same
// size and quick hash, the identity the library knows an original by — is the
// same file at another place: what was read of it stands. Telling the two
// apart reads the first and last 64 KiB of one file or two, once, at the
// replace.

// holdsTheSame reports whether the file at path, the one the title is given,
// holds what the title's old file held: the old original's source says (old,
// with the library's v2 layout), or, of a title whose original was retired,
// its last source; else the old file itself, while it is there. size and qh1
// are the new file's where they were read already ("" where not). What cannot
// be told is another file: the title is analysed again.
func (s *Service) holdsTheSame(ctx context.Context, tx pgx.Tx, src source, old *library.Source, path string, size int64,
	qh1 string) (bool, error) {
	if qh1 != "" {
		was := int64(0)
		hash := ""
		switch {
		case old != nil && old.QH1 != nil:
			was, hash = old.SizeBytes, *old.QH1
		case src.assetID == "":
			var h *string
			err := tx.QueryRow(ctx, `SELECT sizebytes, qh1 FROM com_nalet_katalog_itemsources WHERE item_id = $1
				ORDER BY createdat DESC, id DESC LIMIT 1`, src.itemID).Scan(&was, &h)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return false, err
			}
			if h != nil {
				hash = *h
			}
		}
		if hash != "" {
			return was == size && hash == qh1, nil
		}
	}
	if src.path == "" {
		return false, nil
	}
	was, err := storage.Stat(src.path)
	if err != nil || !was.Mode().IsRegular() {
		return false, nil
	}
	now, err := storage.Stat(path)
	if err != nil || now.Size() != was.Size() {
		return false, nil
	}
	_, a, err := library.QH1(src.path)
	if err != nil {
		return false, nil
	}
	_, b, err := library.QH1(path)
	if err != nil {
		return false, nil
	}
	return a == b, nil
}

// forgetTheAnalysis removes, in tx, what was read of the title's old file and
// players act on: its marks (intro, recap, credits, preview) and its
// chapters, and has its analysis steps wait, so that the title has no marks of
// the old file until the new one is read. A mark an admin set by hand (source
// manual) stays as it is, whether or not it fits the new file, whose length is
// not known yet. Chapters carry no such source: all of them go.
//
// The steps every title runs are added where it has none, and each says it is
// of a new file (processing.NewFileNote). Where steps keep when they were sent
// (retries: migration 033), the analysis is noted as sent here, in the
// replace's own transaction, as a claim notes it before its event goes: one
// whose event never went, the service stopping in between, is taken for failed
// after its step's timeout and sent again.
func forgetTheAnalysis(ctx context.Context, tx pgx.Tx, itemID string, retries bool) error {
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_mediasegments WHERE item_id = $1 AND source IS DISTINCT FROM 'manual'`,
		itemID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemchapters WHERE item_id = $1`, itemID); err != nil {
		return err
	}
	if err := store.ChaptersOfNoRead(ctx, tx, itemID); err != nil {
		return err
	}
	if err := store.DropFrames(ctx, tx, itemID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemprocessingsteps
		(id, createdat, modifiedat, item_id, step, status, attempts)
		SELECT gen_random_uuid()::varchar, now(), now(), $1, st, 'pending', 0 FROM unnest($2::text[]) AS st
		ON CONFLICT (item_id, step) DO NOTHING`, itemID, processing.EveryAnalysisSteps); err != nil {
		return err
	}
	set := `status = 'pending', startedat = NULL, finishedat = NULL, error = NULL, modifiedat = now(), details = $3`
	if retries {
		// the analysis of a new file is no automation's run (runid)
		set += `, failures = 0, nextretryat = NULL, dispatchedat = now(), runid = NULL`
	}
	_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET `+set+` WHERE item_id = $1 AND step = ANY($2)`,
		itemID, processing.AnalyzerSteps, processing.NewFileNote)
	return err
}
