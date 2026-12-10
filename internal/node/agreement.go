package node

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/mertenvg/issuedog/internal/github"
)

// AgreementKind is the kind of the marker that holds an Agreement.
const AgreementKind = "agreement"

// Agreement is what a node's summary comment shows: the outcome agreed so
// far, how to tell it is done, and the plan (docs/v2/record.md, What the
// summary shows).
type Agreement struct {
	Outcome  string   `json:"outcome,omitempty"`
	DoneWhen []string `json:"done_when,omitempty"`
	// Approach is a leaf's plan in a few sentences, or how a parent's
	// outcome will be checked once its sub-issues are merged.
	Approach string `json:"approach,omitempty"`
	// Paths are the paths the plan expects to touch, as CODEOWNERS
	// patterns match them.
	Paths []string `json:"paths,omitempty"`
	// PRTitle is the title a leaf's pull request will carry.
	PRTitle string `json:"pr_title,omitempty"`
	// Children are a parent's sub-issues, in merge order.
	Children []Child `json:"children,omitempty"`
	// Questions are the questions still waiting for a human.
	Questions []string `json:"questions,omitempty"`
}

// Child is one sub-issue of a parent's plan.
type Child struct {
	// Number is the sub-issue's issue number, or 0 until it is created.
	Number   int      `json:"number,omitempty"`
	Title    string   `json:"title"`
	Outcome  string   `json:"outcome"`
	DoneWhen []string `json:"done_when,omitempty"`
	Paths    []string `json:"paths,omitempty"`
	// After are the titles of the siblings that must merge first.
	After []string `json:"after,omitempty"`
}

// SameTerms reports whether a and b agree on everything an approval covers:
// all but the open questions and the sub-issues' numbers. A change to
// anything else is a new revision (docs/v2/record.md, Rules).
func (a Agreement) SameTerms(b Agreement) bool {
	return reflect.DeepEqual(a.terms(), b.terms())
}

// terms is a without what an approval doesn't cover, with empty lists as
// nil so that they compare equal however they were read.
func (a Agreement) terms() Agreement {
	t := Agreement{
		Outcome:  a.Outcome,
		DoneWhen: orNil(a.DoneWhen),
		Approach: a.Approach,
		Paths:    orNil(a.Paths),
		PRTitle:  a.PRTitle,
	}
	for _, c := range a.Children {
		t.Children = append(t.Children, Child{
			Title:    c.Title,
			Outcome:  c.Outcome,
			DoneWhen: orNil(c.DoneWhen),
			Paths:    orNil(c.Paths),
			After:    orNil(c.After),
		})
	}
	return t
}

func orNil(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

// marker is a as a hidden marker: its JSON, base64url-encoded, so no text
// in it can end the marker or be read as one.
func (a Agreement) marker() (string, error) {
	raw, err := json.Marshal(a)
	if err != nil {
		return "", fmt.Errorf("format agreement: %w", err)
	}
	m, err := github.FormatMarker(github.Marker{Kind: AgreementKind, Fields: map[string]string{
		"data": base64.RawURLEncoding.EncodeToString(raw),
	}})
	if err != nil {
		return "", fmt.Errorf("format agreement: %w", err)
	}
	return m, nil
}

func parseAgreement(m github.Marker) (Agreement, error) {
	raw, err := base64.RawURLEncoding.DecodeString(m.Fields["data"])
	if err != nil {
		return Agreement{}, fmt.Errorf("parse agreement: %w", err)
	}
	var a Agreement
	if err := json.Unmarshal(raw, &a); err != nil {
		return Agreement{}, fmt.Errorf("parse agreement: %w", err)
	}
	return a, nil
}
