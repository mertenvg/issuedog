// Package interpret is the interpreter's contract (docs/turns.md): what a
// turn gives Claude, the decision Claude returns, and the checks plain code
// makes on that decision before anything acts on it.
package interpret

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/authority"
	"github.com/mertenvg/issuedog/internal/node"
)

// Schema is the JSON schema of a decision, passed to claude.
//
//go:embed schema.json
var Schema []byte

// System is the conversation run's system prompt.
//
//go:embed system.md
var System []byte

// Kind is which decision a turn ended in.
type Kind string

const (
	Approve Kind = "approve"
	Revise  Kind = "revise"
	Split   Kind = "split"
	Build   Kind = "build"
	Ask     Kind = "ask"
	Adopt   Kind = "adopt"
	Stop    Kind = "stop"
	Resume  Kind = "resume"
	Drop    Kind = "drop"
	Met     Kind = "met"
	Wait    Kind = "wait"
	None    Kind = "none"
)

// The planner's own limit on a split (docs/nodes.md, Limits).
const MaxChildren = 20

// Need is what the people behind a decision of kind k must be
// (docs/turns.md, Decisions). A revision needs nobody: whether it then
// needs approval is the turn loop's question.
func (k Kind) Need() authority.Need {
	switch k {
	case Approve, Drop:
		return authority.NeedApproval
	case Adopt, Stop, Resume:
		return authority.NeedSteer
	}
	return authority.NeedNothing
}

// Proposes reports whether k carries a new agreement.
func (k Kind) Proposes() bool { return k == Revise || k == Split || k == Build }

// Decision is what Claude returns for one turn.
type Decision struct {
	Decision    Kind            `json:"decision"`
	BasedOn     []string        `json:"based_on,omitempty"`
	Understood  string          `json:"understood,omitempty"`
	Reply       string          `json:"reply,omitempty"`
	Questions   []string        `json:"questions,omitempty"`
	Agreement   *node.Agreement `json:"agreement,omitempty"`
	ScopeChange bool            `json:"scope_change,omitempty"`
	Urgent      *bool           `json:"urgent,omitempty"`
	Class       node.Class      `json:"class,omitempty"`
	ClosedAs    node.DropReason `json:"closed_as,omitempty"`
	ParentNote  string          `json:"parent_note,omitempty"`
}

var compiled = sync.OnceValues(func() (*agent.Schema, error) { return agent.CompileSchema(Schema) })

// Parse reads the decision out of a run's raw result and checks it against
// the schema. It doesn't check what the schema can't say; Check does.
func Parse(raw []byte) (Decision, error) {
	schema, err := compiled()
	if err != nil {
		return Decision{}, fmt.Errorf("compile the decision schema: %w", err)
	}
	out, err := agent.Validate(raw, schema)
	if err != nil {
		return Decision{}, fmt.Errorf("read the decision: %w", err)
	}
	var d Decision
	if err := json.Unmarshal(out, &d); err != nil {
		return Decision{}, fmt.Errorf("read the decision: %w", err)
	}
	return d, nil
}

var prTitleRE = regexp.MustCompile(`^(feat|fix|chore): \S.*$`)

// Check reports what is wrong with d beyond the schema, for a turn whose new
// events have the IDs in events, on a node of the repo own, as owner/name:
// a field its kind needs and lacks, an event it names that the turn didn't
// have, a plan that doesn't hold together. An empty own skips the one rule
// that needs it: that a dependency in this repo is written #N.
// A decision that fails is never acted on; the turn is run again.
func (d Decision) Check(events []string, own string) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("decision %s: %s", d.Decision, fmt.Sprintf(format, args...))
	}
	for _, id := range d.BasedOn {
		if !slices.Contains(events, id) {
			return bad("based_on names %s, which isn't one of this turn's events", id)
		}
	}
	if d.Decision.Need() != authority.NeedNothing {
		if len(d.BasedOn) == 0 {
			return bad("based_on is empty, so nobody is behind it")
		}
		if strings.TrimSpace(d.Understood) == "" {
			return bad("understood is empty")
		}
	}
	if d.Urgent != nil && len(d.BasedOn) == 0 {
		return bad("urgent is set with an empty based_on")
	}
	if d.Class != "" && !slices.Contains(node.Classes, d.Class) {
		return bad("class %q isn't bug, enhancement, documentation or question", d.Class)
	}
	switch {
	case d.Decision == Drop && d.ClosedAs == "":
		return bad("closed_as is empty")
	case d.Decision != Drop && d.ClosedAs != "":
		return bad("closed_as goes only with drop")
	case d.ClosedAs != "" && !slices.Contains(node.DropReasons, d.ClosedAs):
		return bad("closed_as %q isn't duplicate, invalid or wontfix", d.ClosedAs)
	}
	// A met may carry the outcome and done-when list it checked, for a node
	// with none agreed yet (docs/turns.md, Decisions).
	if d.Decision.Proposes() && d.Agreement == nil || !d.Decision.Proposes() && d.Decision != Met && d.Agreement != nil {
		return bad("an agreement goes with revise, split and build, may go with met, and goes with nothing else")
	}
	switch d.Decision {
	case Ask:
		if len(d.Questions) == 0 {
			return bad("no questions")
		}
	case Revise, Met:
		a := d.Agreement
		if a == nil {
			break
		}
		if len(a.Children) > 0 || a.PRTitle != "" || len(a.BlockedBy) > 0 {
			return bad("a plan goes with split or build")
		}
		if d.Decision == Met && len(a.DoneWhen) == 0 {
			return bad("no done-when items")
		}
	case Build:
		a := d.Agreement
		switch {
		case len(a.Children) > 0:
			return bad("a leaf has no sub-issues")
		case len(a.DoneWhen) == 0:
			return bad("no done-when items")
		case strings.TrimSpace(a.Approach) == "":
			return bad("no approach")
		case !prTitleRE.MatchString(a.PRTitle) || strings.ContainsAny(a.PRTitle, "\r\n"):
			return bad("pr_title %q isn't feat:, fix: or chore: and a short sentence", a.PRTitle)
		}
		if err := checkDependencies(a.BlockedBy, own); err != nil {
			return bad("%v", err)
		}
	case Split:
		if err := checkChildren(d.Agreement, own); err != nil {
			return bad("%v", err)
		}
	}
	return nil
}

// checkDependencies checks a blocked_by list: each entry is #N or
// owner/name#N, and one in the repo own is written #N.
func checkDependencies(refs []string, own string) error {
	for _, ref := range refs {
		repo, n, ok := node.ParseDependency(ref)
		switch {
		case !ok:
			return fmt.Errorf("blocked_by names %q, which isn't #N or owner/name#N", ref)
		case own != "" && strings.EqualFold(repo, own):
			return fmt.Errorf("blocked_by names %q, which is in this repo: write it as #%d", ref, n)
		}
	}
	return nil
}

func checkChildren(a *node.Agreement, own string) error {
	switch {
	case len(a.Children) == 0:
		return fmt.Errorf("no sub-issues")
	case len(a.Children) > MaxChildren:
		return fmt.Errorf("%d sub-issues, over the limit of %d", len(a.Children), MaxChildren)
	case a.PRTitle != "":
		return fmt.Errorf("a parent has no pull request")
	case len(a.BlockedBy) > 0:
		return fmt.Errorf("a parent's dependencies go on its sub-issues' blocked_by")
	case len(a.DoneWhen) == 0:
		return fmt.Errorf("no done-when items")
	}
	index := map[string]int{}
	for i, c := range a.Children {
		t := strings.TrimSpace(c.Title)
		if c.Repo != "" {
			// A sub-issue in another repo is filed there with its title,
			// outcome and done-when list only (docs/planning.md).
			switch {
			case !isRepo(c.Repo):
				return fmt.Errorf("sub-issue %q has repo %q, which isn't owner/name", t, c.Repo)
			case len(c.Paths) > 0:
				return fmt.Errorf("sub-issue %q is in another repo, so it has no paths", t)
			case len(c.After) > 0:
				return fmt.Errorf("sub-issue %q is in another repo, so it comes after none of its siblings", t)
			case len(c.BlockedBy) > 0:
				return fmt.Errorf("sub-issue %q is in another repo, so it has no blocked_by", t)
			}
		}
		if err := checkDependencies(c.BlockedBy, own); err != nil {
			return fmt.Errorf("sub-issue %q: %w", t, err)
		}
		if _, dup := index[t]; dup {
			return fmt.Errorf("two sub-issues are titled %q", t)
		}
		index[t] = i
	}
	for i, c := range a.Children {
		for _, dep := range c.After {
			j, ok := index[strings.TrimSpace(dep)]
			switch {
			case !ok:
				return fmt.Errorf("sub-issue %q comes after %q, which isn't a sibling", c.Title, dep)
			case j >= i:
				return fmt.Errorf("sub-issue %q comes after %q, which is listed later", c.Title, dep)
			}
		}
	}
	return nil
}

// isRepo reports whether s is owner/name: one slash, no whitespace, and
// both halves non-empty.
func isRepo(s string) bool {
	owner, name, ok := strings.Cut(s, "/")
	return ok && owner != "" && name != "" && !strings.Contains(name, "/") && !strings.ContainsFunc(s, unicode.IsSpace)
}
