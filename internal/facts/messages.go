package facts

import (
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/processing"
)

// topic is a topic of the facts: the name a fact keeps, the topic's own, with
// the installation's prefix, and what a fact of it says.
type topic struct {
	name    string
	topic   func() string
	message func(waiting, head) any
}

var topics = []topic{
	{"catalog.step.ended", func() string { return events.TopicStepEnded }, stepEndedOf},
	{"catalog.original.settled", func() string { return events.TopicOriginalSettled }, originalSettledOf},
	{"catalog.version.verified", func() string { return events.TopicVersionVerified }, versionVerifiedOf},
	{"catalog.scan.finished", func() string { return events.TopicScanFinished }, scanFinishedOf},
	{"catalog.item.matched", func() string { return events.TopicItemMatched }, itemMatchedOf},
	{"catalog.file.wrong", func() string { return events.TopicFileWrong }, fileWrongOf},
}

// waiting is a fact as it waits.
type waiting struct {
	id                       int64
	itemID, extraID, eventID string
	occurredAt               time.Time
	data                     data
}

// data is what the database keeps of a fact (migrations 088, 089 and 092): of
// each topic its own fields.
type data struct {
	Type, ParentID, VersionID, Outcome string

	Step, Status, Error, Details, Code, RunID string
	Attempt                                   int

	SourceID, By string
	Reasons      []string

	ScanID       string
	Added, Known int

	Before, After map[string]string

	Missing map[string]any
	Kept    bool
}

// key is what the fact's message goes by: its title, its extra, or its scan.
func (w waiting) key() string {
	switch {
	case w.extraID != "":
		return w.extraID
	case w.itemID != "":
		return w.itemID
	}
	return w.data.ScanID
}

// occurredAt is how a fact says when, in UTC: always six digits of the second,
// as the database keeps it, so that whoever holds it against a moment of their
// own can tell which came first.
const occurredAt = "2006-01-02T15:04:05.000000Z07:00"

// head is what every fact says: which it is, when, and what of. A scan's is of
// nothing.
type head struct {
	EventID  string `json:"eventId"`
	ItemID   string `json:"itemId,omitempty"`
	ExtraID  string `json:"extraId,omitempty"`
	ParentID string `json:"parentId,omitempty"`
	Type     string `json:"type,omitempty"`
	events.Identity
	OccurredAt string `json:"occurredAt"`
	Source     string `json:"source"`
}

func (w waiting) head(identity events.Identity) head {
	return head{
		EventID: w.eventID, ItemID: w.itemID, ExtraID: w.extraID, ParentID: w.data.ParentID,
		Type: strings.ToLower(strings.TrimSpace(w.data.Type)), Identity: identity,
		OccurredAt: w.occurredAt.UTC().Format(occurredAt), Source: "katalog-manager",
	}
}

type stepEnded struct {
	head
	Step      string `json:"step"`
	Outcome   string `json:"outcome"`
	Reason    string `json:"reason"`
	Attempt   int    `json:"attempt"`
	RunID     string `json:"runId,omitempty"`
	VersionID string `json:"versionId,omitempty"`
}

func stepEndedOf(w waiting, h head) any {
	d := w.data
	outcome, reason := processing.EndedStep{Step: d.Step, Status: d.Status, Code: d.Code, Error: d.Error,
		Details: d.Details}.Outcome()
	return stepEnded{head: h, Step: d.Step, Outcome: outcome, Reason: reason, Attempt: max(d.Attempt, 0),
		RunID: d.RunID, VersionID: d.VersionID}
}

type originalSettled struct {
	head
	Outcome   string   `json:"outcome"`
	SourceID  string   `json:"sourceId,omitempty"`
	VersionID string   `json:"versionId,omitempty"`
	Reasons   []string `json:"reasons,omitempty"`
	By        string   `json:"by,omitempty"`
}

func originalSettledOf(w waiting, h head) any {
	d := w.data
	return originalSettled{head: h, Outcome: d.Outcome, SourceID: d.SourceID, VersionID: d.VersionID,
		Reasons: d.Reasons, By: d.By}
}

type versionVerified struct {
	head
	Outcome   string `json:"outcome"`
	VersionID string `json:"versionId"`
}

func versionVerifiedOf(w waiting, h head) any {
	return versionVerified{head: h, Outcome: w.data.Outcome, VersionID: w.data.VersionID}
}

type scanFinished struct {
	head
	ScanID  string `json:"scanId"`
	Outcome string `json:"outcome"`
	Added   int    `json:"added"`
	Known   int    `json:"known"`
}

func scanFinishedOf(w waiting, h head) any {
	d := w.data
	return scanFinished{head: h, ScanID: d.ScanID, Outcome: d.Outcome, Added: d.Added, Known: d.Known}
}

type itemMatched struct {
	head
	Outcome string            `json:"outcome"`
	Before  map[string]string `json:"before,omitempty"`
	After   map[string]string `json:"after"`
	By      string            `json:"by"`
}

func itemMatchedOf(w waiting, h head) any {
	d := w.data
	return itemMatched{head: h, Outcome: d.Outcome, Before: d.Before, After: d.After, By: d.By}
}

type fileWrong struct {
	head
	Outcome  string         `json:"outcome"`
	By       string         `json:"by"`
	Kept     bool           `json:"kept"`
	SourceID string         `json:"sourceId,omitempty"`
	Missing  map[string]any `json:"missing"`
}

func fileWrongOf(w waiting, h head) any {
	d := w.data
	return fileWrong{head: h, Outcome: d.Outcome, By: d.By, Kept: d.Kept, SourceID: d.SourceID, Missing: d.Missing}
}
