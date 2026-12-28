package querylimit

import (
	"context"
	"encoding/json"
	"errors"

	graphql "github.com/graph-gophers/graphql-go"
)

// Report is what the handler tells of the answer to one request, for a caller
// that has to know whether an operation that failed did something.
type Report struct {
	// Bare asks that an error without a code of its own be answered with the
	// code Failed and nothing else.
	Bare bool
	// BrokeOff: the operation answered errors, and not all of them say that
	// nothing was done.
	BrokeOff bool
	// Errors are the messages of an operation that broke off.
	Errors []string
	// Withheld are the messages a bare answer left out.
	Withheld []string
}

// Failed is the code of an error that a bare answer says nothing else of.
const Failed = "failed"

type reportKey struct{}

// Watched is ctx with the report of the operation served under it.
func Watched(ctx context.Context) (context.Context, *Report) {
	r := &Report{}
	return context.WithValue(ctx, reportKey{}, r), r
}

// IsWatched reports whether the operation served under ctx is watched: its
// caller has to know whether it did something.
func IsWatched(ctx context.Context) bool { return reportOf(ctx) != nil }

func reportOf(ctx context.Context) *Report {
	r, _ := ctx.Value(reportKey{}).(*Report)
	return r
}

// judge notes what an operation that ran answered. An error says nothing was
// done only where it is a refusal of the operation's own field
// (saysNothingDone), and no field of the answer holds a value: any other, a resolver that
// panicked, an error of a field below and one of none are not known to have
// left everything as it was.
func (r *Report) judge(res *graphql.Response) {
	if len(res.Errors) == 0 {
		return
	}
	answered := holdsAValue(res.Data)
	for _, e := range res.Errors {
		if answered || len(e.Path) != 1 || !saysNothingDone(e.ResolverError) {
			r.BrokeOff = true
		}
	}
	if r.BrokeOff {
		for _, e := range res.Errors {
			r.Errors = append(r.Errors, e.Message)
		}
	}
}

// withhold takes the text out of every error without a code, where the answer
// is to be bare: what such an error says is about the inside of the service.
func (r *Report) withhold(res *graphql.Response) {
	if !r.Bare {
		return
	}
	for _, e := range res.Errors {
		if code, _ := e.Extensions["code"].(string); code != "" {
			continue
		}
		r.Withheld = append(r.Withheld, e.Message)
		e.Message, e.Extensions = Failed, map[string]any{"code": Failed}
	}
}

// saysNothingDone reports whether err is a refusal given before anything was
// written: one with a code, or one that says so itself (NothingDone).
func saysNothingDone(err error) bool {
	var coded interface{ Extensions() map[string]any }
	if errors.As(err, &coded) {
		code, _ := coded.Extensions()["code"].(string)
		return code != ""
	}
	var unbegun interface{ NothingDone() bool }
	return errors.As(err, &unbegun) && unbegun.NothingDone()
}

// holdsAValue reports whether a field of an answer's data is not null.
func holdsAValue(data json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return false
	}
	for _, v := range fields {
		if string(v) != "null" {
			return true
		}
	}
	return false
}
