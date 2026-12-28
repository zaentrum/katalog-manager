package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

const commandKeysTable = "com_nalet_katalog_commandkeys"

// EnsureCommandKeys applies db/migrations/081_command_keys.sql when its table
// is missing. Without it no call with a key is carried out.
func (s *Store) EnsureCommandKeys(ctx context.Context) error {
	return s.applyLocked(ctx, commandKeysReady, migrations.CommandKeys)
}

func commandKeysReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass('`+commandKeysTable+`') IS NOT NULL`).Scan(&ok)
	return ok, err
}

// CommandKeysReady reports whether migration 081 is in place.
func (s *Store) CommandKeysReady(ctx context.Context) (bool, error) {
	return commandKeysReady(ctx, s.pool)
}

// CommandKey is the key of one call, of its caller, with the hash of the
// request it came with.
type CommandKey struct {
	Caller, Key, Request string
	// Command is an automation's command; By whose the key is.
	Command, By string
}

// CommandAnswer is what a call was answered.
type CommandAnswer struct {
	Status int
	Type   string
	Body   []byte
}

// KeyState is what a claim of a key found.
type KeyState int

const (
	// KeyTaken: nobody had the key. The call that claimed it is to be carried
	// out, and is the only one that ever is.
	KeyTaken KeyState = iota
	// KeyAnswered: the first call with it was answered.
	KeyAnswered
	// KeyRunning: the first call with it still runs.
	KeyRunning
	// KeyBrokenOff: the first call with it ended without an answer.
	KeyBrokenOff
	// KeyUsed: the key is another request's.
	KeyUsed
)

// ClaimCommandKey writes k down for the execution holder, unless it is there:
// then it says what became of its first call, and answers that call's answer
// where there is one. A call that has not said it runs for stale broke off.
// A key is kept for kept, counted from its first call, and then free again.
func (s *Store) ClaimCommandKey(ctx context.Context, k CommandKey, holder string, stale, kept time.Duration) (KeyState, CommandAnswer, error) {
	var none CommandAnswer
	// Those whose time is over go, this one with them; a call that still says
	// it runs stays.
	if _, err := s.pool.Exec(ctx, `DELETE FROM `+commandKeysTable+`
		WHERE startedat < now() - make_interval(secs => $1)
		  AND (status IS NOT NULL OR seenat < now() - make_interval(secs => $2))`,
		kept.Seconds(), stale.Seconds()); err != nil {
		return 0, none, err
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO `+commandKeysTable+` (caller, key, request, command, actor, holder)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (caller, key) DO NOTHING`,
		k.Caller, k.Key, k.Request, k.Command, k.By, holder)
	if err != nil {
		return 0, none, err
	}
	if tag.RowsAffected() == 1 {
		return KeyTaken, none, nil
	}
	var (
		request, by string
		status      *int
		ctype       *string
		a           CommandAnswer
		broke       bool
	)
	err = s.pool.QueryRow(ctx, `SELECT request, actor, status, contenttype, body, seenat < now() - make_interval(secs => $3)
		FROM `+commandKeysTable+` WHERE caller = $1 AND key = $2`, k.Caller, k.Key, stale.Seconds()).
		Scan(&request, &by, &status, &ctype, &a.Body, &broke)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// Gone between the two: asked again, it is claimed.
		return KeyRunning, none, nil
	case err != nil:
		return 0, none, err
	case request != k.Request || by != k.By:
		return KeyUsed, none, nil
	case status != nil:
		a.Status = *status
		if ctype != nil {
			a.Type = *ctype
		}
		return KeyAnswered, a, nil
	case broke:
		return KeyBrokenOff, none, nil
	}
	return KeyRunning, none, nil
}

// BeatCommandKey says that the execution holder of k's call still runs.
func (s *Store) BeatCommandKey(ctx context.Context, k CommandKey, holder string) error {
	_, err := s.pool.Exec(ctx, `UPDATE `+commandKeysTable+` SET seenat = now()
		WHERE caller = $1 AND key = $2 AND holder = $3 AND status IS NULL`, k.Caller, k.Key, holder)
	return err
}

// AnswerCommandKey keeps the answer of the execution holder of k's call.
func (s *Store) AnswerCommandKey(ctx context.Context, k CommandKey, holder string, a CommandAnswer) error {
	tag, err := s.pool.Exec(ctx, `UPDATE `+commandKeysTable+` SET status = $4, contenttype = $5, body = $6
		WHERE caller = $1 AND key = $2 AND holder = $3 AND status IS NULL`, k.Caller, k.Key, holder, a.Status, a.Type, a.Body)
	if err == nil && tag.RowsAffected() != 1 {
		err = errors.New("the key is no longer this call's")
	}
	return err
}

// BreakCommandKey notes that the execution holder of k's call ended without an
// answer.
func (s *Store) BreakCommandKey(ctx context.Context, k CommandKey, holder string) error {
	_, err := s.pool.Exec(ctx, `UPDATE `+commandKeysTable+` SET seenat = '-infinity'
		WHERE caller = $1 AND key = $2 AND holder = $3 AND status IS NULL`, k.Caller, k.Key, holder)
	return err
}
