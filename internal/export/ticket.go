package export

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// Path is the route an export is had at, before the item's id.
const Path = "/api/manage/export/"

// Link is a link to an export with a ticket, and when the ticket ends.
type Link struct {
	URL       string
	ExpiresAt time.Time
}

// Request makes a link to the export of the item id from source, for actor. It
// is refused as the export would be.
func (s *Service) Request(ctx context.Context, id string, source Source, actor string) (Link, error) {
	t, err := s.Title(ctx, id)
	if err != nil {
		return Link{}, err
	}
	switch source {
	case FromOriginal:
		_, err = s.Original(ctx, t.ItemID)
	default:
		if _, err = s.Plan(ctx, t); err == nil && s.Running() >= Joins {
			err = busy
		}
	}
	if err != nil {
		return Link{}, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Link{}, err
	}
	ticket := base64.RawURLEncoding.EncodeToString(raw)
	now := s.Now()
	ends := now.Add(TicketLife)
	err = s.store.PutExportTicket(ctx, store.ExportTicket{Hash: hashOf(ticket), ItemID: id, Source: string(source),
		Actor: actor, ExpiresAt: ends}, now)
	if err != nil {
		return Link{}, err
	}
	q := url.Values{"source": {string(source)}, "ticket": {ticket}}
	return Link{URL: Path + url.PathEscape(id) + "?" + q.Encode(), ExpiresAt: ends}, nil
}

// Redeem takes ticket, which starts one download: the source it is of and who
// asked for it; ok is false for a ticket that is none, was used, expired, or is
// of another title or another source than asked ("" asks none).
func (s *Service) Redeem(ctx context.Context, ticket, id string, asked Source) (source Source, actor string, ok bool, err error) {
	t, err := s.store.TakeExportTicket(ctx, hashOf(ticket), s.Now())
	if err != nil || t == nil || t.ItemID != id || (asked != "" && string(asked) != t.Source) {
		return "", "", false, err
	}
	return Source(t.Source), t.Actor, true, nil
}

func hashOf(ticket string) string {
	sum := sha256.Sum256([]byte(ticket))
	return hex.EncodeToString(sum[:])
}
