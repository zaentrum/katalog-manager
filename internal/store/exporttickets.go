package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

const exportTicketsTable = "com_nalet_katalog_exporttickets"

// EnsureExportTickets applies db/migrations/079_export_tickets.sql when its
// table is missing. Without it no link to an export is made.
func (s *Store) EnsureExportTickets(ctx context.Context) error {
	var there bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, exportTicketsTable).Scan(&there); err != nil || there {
		return err
	}
	_, err := s.pool.Exec(ctx, migrations.ExportTickets)
	return err
}

// ExportTicket is a ticket as it is kept: by its hash, of one title and one
// source, for whom it was made and until when it starts a download.
type ExportTicket struct {
	Hash, ItemID, Source, Actor string
	ExpiresAt                   time.Time
}

// PutExportTicket keeps t, and drops those that expired before now.
func (s *Store) PutExportTicket(ctx context.Context, t ExportTicket, now time.Time) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM `+exportTicketsTable+` WHERE expiresat < $1`, now); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO `+exportTicketsTable+` (hash, item_id, source, actor, expiresat)
		VALUES ($1, $2, $3, $4, $5)`, t.Hash, t.ItemID, t.Source, t.Actor, t.ExpiresAt)
	return err
}

// TakeExportTicket takes the ticket of hash out, so that it starts one
// download alone; nil when there is none, or it expired before now.
func (s *Store) TakeExportTicket(ctx context.Context, hash string, now time.Time) (*ExportTicket, error) {
	t := ExportTicket{Hash: hash}
	err := s.pool.QueryRow(ctx, `DELETE FROM `+exportTicketsTable+` WHERE hash = $1
		RETURNING item_id, source, actor, expiresat`, hash).Scan(&t.ItemID, &t.Source, &t.Actor, &t.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && now.After(t.ExpiresAt)) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}
