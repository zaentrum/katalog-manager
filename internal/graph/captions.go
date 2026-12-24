package graph

import (
	"context"
	"strings"

	"github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/captions"
	"github.com/zaentrum/katalog-manager/internal/library"
)

// CaptionReads is how far the closed captions are, and the backfill
// (captions.Service).
func (r *Resolver) CaptionReads(ctx context.Context) (*captionsProgressResolver, error) {
	if err := r.allow(ctx, "Query.captionReads"); err != nil {
		return nil, err
	}
	p, err := captions.New(r.store).Progress(ctx)
	if err != nil {
		return nil, err
	}
	return &captionsProgressResolver{m: p}, nil
}

type captionsProgressResolver struct{ m captions.Progress }

func (r *captionsProgressResolver) Originals() int32      { return int32(r.m.Originals) }
func (r *captionsProgressResolver) Read() int32           { return int32(r.m.Read) }
func (r *captionsProgressResolver) WithCaptions() int32   { return int32(r.m.WithCaptions) }
func (r *captionsProgressResolver) ToRead() int32         { return int32(r.m.ToRead) }
func (r *captionsProgressResolver) LengthMismatch() int32 { return int32(r.m.LengthMismatch) }
func (r *captionsProgressResolver) AwaitingRecord() int32 { return int32(r.m.AwaitingRecord) }
func (r *captionsProgressResolver) LengthMismatches() []string {
	if r.m.LengthMismatches == nil {
		return []string{}
	}
	return r.m.LengthMismatches
}

// Packaged, PackagesRead and PackagesWithCaptions are 0: packages are not
// read for closed captions (the gate asks the original alone); the fields
// stay for the clients that read them.
func (r *captionsProgressResolver) Packaged() int32             { return 0 }
func (r *captionsProgressResolver) PackagesRead() int32         { return 0 }
func (r *captionsProgressResolver) PackagesWithCaptions() int32 { return 0 }
func (r *captionsProgressResolver) Failed() int32               { return int32(r.m.Failed) }
func (r *captionsProgressResolver) InFlight() int32             { return int32(r.m.InFlight) }
func (r *captionsProgressResolver) HandedOutLastHour() int32    { return int32(r.m.HandedOutLastHour) }
func (r *captionsProgressResolver) LastReadAt() *graphql.Time   { return gtimeUTC(r.m.LastReadAt) }
func (r *captionsProgressResolver) Backfill() bool              { return r.m.Settings.On }
func (r *captionsProgressResolver) Window() string              { return r.m.Settings.Window.String() }
func (r *captionsProgressResolver) MaxInFlight() int32          { return int32(r.m.Settings.Inflight) }
func (r *captionsProgressResolver) MaxPerHour() int32           { return int32(r.m.Settings.Rate) }
func (r *captionsProgressResolver) Lease() string               { return library.DurationText(r.m.Settings.Lease) }
func (r *captionsProgressResolver) Idle() *string {
	if r.m.Idle == "" {
		return nil
	}
	return &r.m.Idle
}

func (r *captionsProgressResolver) AwaitingScan() int32          { return int32(r.m.AwaitingScan) }
func (r *captionsProgressResolver) Scanned() int32               { return int32(r.m.Scanned) }
func (r *captionsProgressResolver) ScansInconclusive() int32     { return int32(r.m.ScansInconclusive) }
func (r *captionsProgressResolver) ScansFailed() int32           { return int32(r.m.ScansFailed) }
func (r *captionsProgressResolver) ScansHeld() int32             { return int32(r.m.ScansHeld) }
func (r *captionsProgressResolver) Scanning() int32              { return int32(r.m.Scanning) }
func (r *captionsProgressResolver) ScansLastDay() int32          { return int32(r.m.ScansLastDay) }
func (r *captionsProgressResolver) Scan() bool                   { return r.m.Settings.Scan }
func (r *captionsProgressResolver) MaxScansPerDay() int32        { return int32(r.m.Settings.ScansPerDay) }
func (r *captionsProgressResolver) ScannerSeenAt() *graphql.Time { return gtimeUTC(r.m.ScannerSeenAt) }
func (r *captionsProgressResolver) ScanIdle() *string {
	if r.m.ScanIdle == "" {
		return nil
	}
	return &r.m.ScanIdle
}
func (r *captionsProgressResolver) ScanProblems() []captionScanProblemResolver {
	out := make([]captionScanProblemResolver, len(r.m.ScanProblems))
	for i, p := range r.m.ScanProblems {
		out[i] = captionScanProblemResolver{p}
	}
	return out
}

type captionScanProblemResolver struct{ m captions.ScanProblem }

func (r captionScanProblemResolver) State() string    { return strings.ToUpper(r.m.State) }
func (r captionScanProblemResolver) Reason() string   { return r.m.Reason }
func (r captionScanProblemResolver) Originals() int32 { return int32(r.m.Originals) }

// RetryCaptionScans has the originals whose scans were given up wait for one
// again, and answers how many (captions.Service.RetryScans).
func (r *Resolver) RetryCaptionScans(ctx context.Context) (int32, error) {
	if err := r.allow(ctx, "Mutation.retryCaptionScans"); err != nil {
		return 0, err
	}
	n, err := captions.New(r.store).RetryScans(ctx)
	return int32(n), err
}

// ExtrasGated is whether the retire job's extras step goes through the
// deletion gate (library.ExtrasGated).
func (r *captionsProgressResolver) ExtrasGated() bool { return library.ExtrasGated }

func (r *captionsProgressResolver) Problems() []string {
	if r.m.Settings.Problems == nil {
		return []string{}
	}
	return r.m.Settings.Problems
}
