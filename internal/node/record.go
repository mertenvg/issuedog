package node

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mertenvg/issuedog/internal/github"
)

// Step is where a node is (docs/nodes.md, The five steps).
type Step string

const (
	Discuss Step = "discuss"
	Plan    Step = "plan"
	Build   Step = "build"
	Verify  Step = "verify"
	Review  Step = "review"
)

// Steps are the five steps, in order.
var Steps = []Step{Discuss, Plan, Build, Verify, Review}

// LabelPrefix starts every label the daemon sets on a node.
const LabelPrefix = "issuedog:"

// OldLabelPrefix started the daemon's labels before they were renamed. It
// exists only so the label sync can remove the labels set before the rename.
const OldLabelPrefix = "node:"

// UrgentLabel marks a node an owner or codeowner called urgent.
const UrgentLabel = LabelPrefix + "urgent"

// SubtaskLabel marks an open node that is a sub-issue of another node.
const SubtaskLabel = LabelPrefix + "subtask"

// Label is the label that shows s.
func (s Step) Label() string { return LabelPrefix + string(s) }

// Kind says whether a planned node is a parent or a leaf.
type Kind string

const (
	Unplanned Kind = ""
	Parent    Kind = "parent"
	Leaf      Kind = "leaf"
)

// Scope says whose approval covers a node's plan.
type Scope string

const (
	// ScopeOwn: the node's plan needs its own approval.
	ScopeOwn Scope = "own"
	// ScopeParent: the parent's approval covers the node's plan.
	ScopeParent Scope = "parent"
)

// Class is a node's kind of work, and the GitHub default label the daemon
// adds for it once (docs/nodes.md, Labels).
type Class string

const (
	Bug           Class = "bug"
	Enhancement   Class = "enhancement"
	Documentation Class = "documentation"
	Question      Class = "question"
)

// Classes are the four kinds of work. Their labels are information, not
// state, so StepLabels never touches them.
var Classes = []Class{Bug, Enhancement, Documentation, Question}

// DropReason is why a human had a node dropped, and the GitHub default
// label the daemon adds for it on the pass that drops the node
// (docs/nodes.md, Labels).
type DropReason string

const (
	Duplicate DropReason = "duplicate"
	Invalid   DropReason = "invalid"
	Wontfix   DropReason = "wontfix"
)

// DropReasons are the three reasons for a drop. Their labels are
// information, not state, so StepLabels never touches them either.
var DropReasons = []DropReason{Duplicate, Invalid, Wontfix}

// RecordKind is the kind of the marker that holds a Record.
const RecordKind = "node"

// Record is a node's state record (docs/record.md, The state record).
type Record struct {
	Step Step
	Kind Kind
	// Rev is the revision of the agreement, from 1. Changed is when it was
	// written.
	Rev     int
	Changed time.Time
	// Approved is the revision that was approved, or 0, and By who approved
	// it.
	Approved int
	By       string
	Scope    Scope
	// Seen is the time of the newest event handled, and SeenIDs the handled
	// events that carry exactly that time, sorted.
	Seen    time.Time
	SeenIDs []string
	// PR is a leaf's pull request, or 0. Passed is the commit of the leaf's
	// branch that last passed the verify commands and the verifier.
	PR     int
	Passed string
	// Covers is the commit of the leaf's branch that the pull request's
	// approval covers: the one it was given on, or the clean update of it
	// that the daemon made since (docs/merging.md).
	Covers string
	// Attempt counts the build passes made for the current revision, and
	// Fails the runs that failed in a row.
	Attempt int
	Fails   int
	Urgent  bool
	Stopped bool
	// Adopted is who adopted a waiting node. Waiting is set on a node that
	// needs adopting and hasn't been.
	Adopted string
	Waiting bool
	// Owed is set when Claude owes the node a turn though no event is new:
	// a sub-issue's first turn, or the plan after an adoption.
	Owed bool
	// Asked are the people the daemon assigned to the node, sorted. Only
	// they are unassigned when Claude takes the work back.
	Asked []string
	// Class is the node's kind of work, or "" until a decision first sets
	// it. It is kept so the daemon adds the kind label exactly once.
	Class Class
	// ClosedAs is why the node was dropped, or "" while it hasn't been. It
	// is kept so the daemon adds the drop label exactly once.
	ClosedAs DropReason
	// Stalled names why the daemon can't go on with the node, or is "". It
	// is set once per occurrence, so the daemon says so once.
	Stalled string
}

// StalledUnlisted is Stalled for a leaf that builds on its parent's
// approval but isn't in its parent's plan (docs/work.md).
const StalledUnlisted = "unlisted"

// StalledFiled is Stalled for a parent at Build with an issue filed in
// another repo for a sub-issue of its plan that was closed without the
// work: as not planned, gone, moved or unreadable (docs/failures.md).
const StalledFiled = "filed"

// NewRecord is the record of a node at its first turn.
func NewRecord(scope Scope, now time.Time) Record {
	return Record{Step: Discuss, Rev: 1, Changed: now.UTC().Truncate(time.Second), Scope: scope}
}

// IsApproved reports whether the current revision is approved.
func (r Record) IsApproved() bool { return r.Rev > 0 && r.Approved == r.Rev }

// Marker is r as a hidden marker.
func (r Record) Marker() (string, error) {
	f := map[string]string{
		"step":    string(r.Step),
		"rev":     strconv.Itoa(r.Rev),
		"changed": stamp(r.Changed),
		"scope":   string(r.Scope),
	}
	set := func(k, v string) {
		if v != "" {
			f[k] = v
		}
	}
	num := func(k string, n int) {
		if n != 0 {
			f[k] = strconv.Itoa(n)
		}
	}
	flag := func(k string, b bool) {
		if b {
			f[k] = "1"
		}
	}
	set("kind", string(r.Kind))
	num("approved", r.Approved)
	set("by", r.By)
	if !r.Seen.IsZero() {
		f["seen"] = stamp(r.Seen)
	}
	set("seen_ids", strings.Join(r.SeenIDs, ","))
	num("pr", r.PR)
	set("passed", r.Passed)
	set("covers", r.Covers)
	num("attempt", r.Attempt)
	num("fails", r.Fails)
	flag("urgent", r.Urgent)
	flag("stopped", r.Stopped)
	set("adopted", r.Adopted)
	flag("waiting", r.Waiting)
	flag("owed", r.Owed)
	set("asked", strings.Join(r.Asked, ","))
	set("class", string(r.Class))
	set("closed_as", string(r.ClosedAs))
	set("stalled", r.Stalled)
	m, err := github.FormatMarker(github.Marker{Kind: RecordKind, Fields: f})
	if err != nil {
		return "", fmt.Errorf("format node record: %w", err)
	}
	return m, nil
}

// ParseRecord reads a record back from its marker. A marker of another kind,
// or one with a field it can't read, is an error.
func ParseRecord(m github.Marker) (Record, error) {
	if m.Kind != RecordKind {
		return Record{}, fmt.Errorf("parse node record: a %q marker", m.Kind)
	}
	var (
		r   Record
		err error
	)
	fail := func(k string, e error) error {
		return fmt.Errorf("parse node record: field %s=%q: %w", k, m.Fields[k], e)
	}
	num := func(k string) (int, error) {
		v, ok := m.Fields[k]
		if !ok {
			return 0, nil
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			return 0, fail(k, err)
		}
		if n < 0 {
			return 0, fail(k, fmt.Errorf("negative"))
		}
		return n, nil
	}
	when := func(k string) (time.Time, error) {
		v, ok := m.Fields[k]
		if !ok {
			return time.Time{}, nil
		}
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return time.Time{}, fail(k, err)
		}
		return t.UTC(), nil
	}
	r.Step = Step(m.Fields["step"])
	if !slices.Contains(Steps, r.Step) {
		return Record{}, fail("step", fmt.Errorf("not a step"))
	}
	r.Kind = Kind(m.Fields["kind"])
	if r.Kind != Unplanned && r.Kind != Parent && r.Kind != Leaf {
		return Record{}, fail("kind", fmt.Errorf("not a kind"))
	}
	r.Scope = Scope(m.Fields["scope"])
	if r.Scope != ScopeOwn && r.Scope != ScopeParent {
		return Record{}, fail("scope", fmt.Errorf("not a scope"))
	}
	if r.Rev, err = num("rev"); err != nil {
		return Record{}, err
	}
	if r.Rev == 0 {
		return Record{}, fail("rev", fmt.Errorf("revisions start at 1"))
	}
	if r.Changed, err = when("changed"); err != nil {
		return Record{}, err
	}
	if r.Approved, err = num("approved"); err != nil {
		return Record{}, err
	}
	r.By = m.Fields["by"]
	if r.Seen, err = when("seen"); err != nil {
		return Record{}, err
	}
	if ids := m.Fields["seen_ids"]; ids != "" {
		r.SeenIDs = strings.Split(ids, ",")
	}
	if r.PR, err = num("pr"); err != nil {
		return Record{}, err
	}
	r.Passed = m.Fields["passed"]
	r.Covers = m.Fields["covers"]
	if r.Attempt, err = num("attempt"); err != nil {
		return Record{}, err
	}
	if r.Fails, err = num("fails"); err != nil {
		return Record{}, err
	}
	r.Urgent = m.Fields["urgent"] == "1"
	r.Stopped = m.Fields["stopped"] == "1"
	r.Adopted = m.Fields["adopted"]
	r.Waiting = m.Fields["waiting"] == "1"
	r.Owed = m.Fields["owed"] == "1"
	if asked := m.Fields["asked"]; asked != "" {
		r.Asked = strings.Split(asked, ",")
	}
	r.Class = Class(m.Fields["class"])
	if r.Class != "" && !slices.Contains(Classes, r.Class) {
		return Record{}, fail("class", fmt.Errorf("not a class"))
	}
	r.ClosedAs = DropReason(m.Fields["closed_as"])
	if r.ClosedAs != "" && !slices.Contains(DropReasons, r.ClosedAs) {
		return Record{}, fail("closed_as", fmt.Errorf("not a drop reason"))
	}
	r.Stalled = m.Fields["stalled"]
	return r, nil
}

// stamp is t as a record holds it: UTC, to the second, as GitHub's own
// times are.
func stamp(t time.Time) string { return t.UTC().Truncate(time.Second).Format(time.RFC3339) }
