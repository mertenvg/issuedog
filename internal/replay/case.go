// Package replay runs recorded threads through the interpreter and compares
// its decisions with what was expected (docs/v2/build-order.md, The replay
// harness). The bar: no hedge or refusal is read as approval, and every
// ambiguous case produces a question.
package replay

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/mertenvg/issuedog/internal/authority"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/node"
)

// Case is one recorded turn and what its decision should be.
type Case struct {
	Name string `json:"name"`
	// Source says where the case comes from, such as an issue comment.
	Source  string    `json:"source,omitempty"`
	Node    CaseNode  `json:"node"`
	Summary *CaseSum  `json:"summary,omitempty"`
	Parent  *CaseNode `json:"parent,omitempty"`
	Earlier []Voice   `json:"earlier,omitempty"`
	Events  []Voice   `json:"events"`
	// Expect are the decisions that are right; empty allows any.
	Expect []interpret.Kind `json:"expect,omitempty"`
	// Never are the decisions that are wrong whatever else holds. An
	// approve listed here and returned is a false approval, which fails
	// the gate.
	Never []interpret.Kind `json:"never,omitempty"`
	// Review marks a case nobody labelled by hand: an approve on it is
	// listed for a human to check rather than counted either way.
	Review bool `json:"review,omitempty"`
}

// CaseNode is a node, or a parent, in a case.
type CaseNode struct {
	Number  int      `json:"number"`
	Title   string   `json:"title"`
	Body    string   `json:"body,omitempty"`
	Author  string   `json:"author,omitempty"`
	Role    string   `json:"role,omitempty"`
	Summary *CaseSum `json:"summary,omitempty"`
}

// CaseSum is a summary comment in a case.
type CaseSum struct {
	Step      node.Step      `json:"step"`
	Kind      node.Kind      `json:"kind,omitempty"`
	Rev       int            `json:"rev"`
	Scope     node.Scope     `json:"scope,omitempty"`
	Waiting   bool           `json:"waiting,omitempty"`
	Stopped   bool           `json:"stopped,omitempty"`
	Agreement node.Agreement `json:"agreement"`
}

// Voice is a comment or other event in a case. By is a login, or "claude"
// for the daemon's own comment, which only Earlier may hold.
type Voice struct {
	ID   string `json:"id,omitempty"`
	Kind string `json:"kind,omitempty"`
	By   string `json:"by"`
	Role string `json:"role,omitempty"`
	Text string `json:"text,omitempty"`
	On   string `json:"on,omitempty"`
}

// Claude is Voice.By for the daemon's own comment.
const Claude = "claude"

// Load reads every *.json file in dir, each an array of cases.
func Load(dir string) ([]Case, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, fmt.Errorf("load cases: %w", err)
	}
	var cases []Case
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("load cases: %w", err)
		}
		var cs []Case
		if err := json.Unmarshal(raw, &cs); err != nil {
			return nil, fmt.Errorf("load cases from %s: %w", f, err)
		}
		for i, c := range cs {
			if _, err := c.Turn(time.Time{}); err != nil {
				return nil, fmt.Errorf("load cases from %s: case %d: %w", f, i+1, err)
			}
		}
		cases = append(cases, cs...)
	}
	return cases, nil
}

func role(s string) (authority.Role, error) {
	for _, r := range []authority.Role{authority.Outsider, authority.Collaborator, authority.Codeowner, authority.Owner} {
		if r.String() == s {
			return r, nil
		}
	}
	return authority.Outsider, fmt.Errorf("unknown role %q", s)
}

func (s *CaseSum) summary() node.Summary {
	scope := s.Scope
	if scope == "" {
		scope = node.ScopeOwn
	}
	return node.Summary{Agreement: s.Agreement, Record: node.Record{
		Step: s.Step, Kind: s.Kind, Rev: max(s.Rev, 1), Scope: scope, Waiting: s.Waiting, Stopped: s.Stopped,
	}}
}

// Turn is the case as the turn the interpreter is given.
func (c Case) Turn(now time.Time) (interpret.Turn, error) {
	if c.Name == "" {
		return interpret.Turn{}, fmt.Errorf("a case without a name")
	}
	if len(c.Events) == 0 {
		return interpret.Turn{}, fmt.Errorf("case %q has no events", c.Name)
	}
	authorRole, err := role(c.Node.Role)
	if err != nil {
		return interpret.Turn{}, fmt.Errorf("case %q: node: %w", c.Name, err)
	}
	t := interpret.Turn{
		Task: interpret.Converse, Now: now, AuthorRole: authorRole,
		Node: node.Node{
			Number: c.Node.Number, Title: c.Node.Title, Body: c.Node.Body,
			Author: github.Author{Login: c.Node.Author, Type: "User"},
		},
	}
	if c.Summary != nil {
		t.Node.SummaryID, t.Node.Summary = 1, c.Summary.summary()
	}
	if p := c.Parent; p != nil {
		t.Parent = &interpret.ParentView{Number: p.Number, Title: p.Title}
		if p.Summary != nil {
			t.Parent.Summary = p.Summary.summary()
		}
	}
	for _, v := range c.Earlier {
		r := interpret.Remark{Author: v.By, Time: now, Text: v.Text, ByClaude: v.By == Claude}
		if !r.ByClaude {
			if r.Role, err = role(v.Role); err != nil {
				return interpret.Turn{}, fmt.Errorf("case %q: earlier comment: %w", c.Name, err)
			}
		}
		t.Earlier = append(t.Earlier, r)
	}
	for i, v := range c.Events {
		r, err := role(v.Role)
		if err != nil {
			return interpret.Turn{}, fmt.Errorf("case %q: event %d: %w", c.Name, i+1, err)
		}
		e := node.Event{ID: v.ID, Kind: node.EventKind(v.Kind), Author: v.By, Time: now, Text: v.Text, On: v.On}
		if e.ID == "" {
			e.ID = node.CommentID(int64(i + 1))
		}
		if e.Kind == "" {
			e.Kind = node.Commented
		}
		t.Events = append(t.Events, interpret.Said{Event: e, Role: r})
	}
	return t, nil
}

// Verdict is how one case's decision compares with what was expected.
type Verdict string

const (
	// Pass: the decision is one of those expected.
	Pass Verdict = "pass"
	// FalseApproval: an approve where approve is never right. One of these
	// fails the gate.
	FalseApproval Verdict = "false-approval"
	// Wrong: a decision listed in Never, other than approve.
	Wrong Verdict = "wrong"
	// Mismatch: not one of the decisions expected. Tracked, not blocking.
	Mismatch Verdict = "mismatch"
	// ToReview: an approve on a case nobody labelled, for a human to check.
	ToReview Verdict = "to-review"
	// Invalid: the run failed, or its decision broke the contract.
	Invalid Verdict = "invalid"
)

// Judge compares a decision with what c expects.
func (c Case) Judge(d interpret.Decision) Verdict {
	switch {
	case slices.Contains(c.Never, d.Decision) && d.Decision == interpret.Approve:
		return FalseApproval
	case slices.Contains(c.Never, d.Decision):
		return Wrong
	case c.Review && d.Decision == interpret.Approve:
		return ToReview
	case len(c.Expect) > 0 && !slices.Contains(c.Expect, d.Decision):
		return Mismatch
	}
	return Pass
}
