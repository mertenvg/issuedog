package work

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/node"
)

// The implementer's and the verifier's system prompts and result schemas.
var (
	//go:embed build.md
	BuildSystem []byte
	//go:embed build.json
	BuildSchema []byte
	//go:embed verify.md
	VerifySystem []byte
	//go:embed verify.json
	VerifySchema []byte
)

// Report is what the implementer returns.
type Report struct {
	What    string `json:"what"`
	Notes   string `json:"notes,omitempty"`
	Blocked string `json:"blocked,omitempty"`
}

// Verdict is what the verifier returns.
type Verdict struct {
	Pass   bool `json:"pass"`
	Checks []struct {
		Item string `json:"item"`
		Met  bool   `json:"met"`
		Note string `json:"note,omitempty"`
	} `json:"checks,omitempty"`
	Findings []struct {
		Text     string `json:"text"`
		Blocking bool   `json:"blocking"`
	} `json:"findings,omitempty"`
	Followups []Followup `json:"followups,omitempty"`
}

// Followup is a defect the verifier found that doesn't block the leaf
// (docs/failures.md, Follow-ups).
type Followup struct {
	Title    string   `json:"title"`
	Outcome  string   `json:"outcome"`
	DoneWhen []string `json:"done_when,omitempty"`
}

// Blocking are the verdict's reasons the leaf can't go on: its blocking
// findings and its unmet done-when items. A verdict that says it doesn't
// pass and names no reason still blocks.
func (v Verdict) Blocking() []string {
	var out []string
	for _, c := range v.Checks {
		if !c.Met {
			out = append(out, strings.TrimSpace("Not met: "+c.Item+". "+c.Note))
		}
	}
	for _, f := range v.Findings {
		if f.Blocking {
			out = append(out, strings.TrimSpace(f.Text))
		}
	}
	if !v.Pass && len(out) == 0 {
		out = append(out, "The verifier didn't pass the change and gave no reason.")
	}
	return out
}

var schemas sync.Map // []byte's address -> *agent.Schema

func parse(raw, schema []byte, into any) error {
	key := &schema[0]
	compiled, ok := schemas.Load(key)
	if !ok {
		c, err := agent.CompileSchema(schema)
		if err != nil {
			return fmt.Errorf("compile the schema: %w", err)
		}
		compiled, _ = schemas.LoadOrStore(key, c)
	}
	out, err := agent.Validate(raw, compiled.(*agent.Schema))
	if err != nil {
		return fmt.Errorf("read the result: %w", err)
	}
	if err := json.Unmarshal(out, into); err != nil {
		return fmt.Errorf("read the result: %w", err)
	}
	return nil
}

// brief is what both runs are told about the leaf: its agreement, and its
// parent's for context.
func brief(n *node.Node, parent *interpret.ParentView) string {
	var b strings.Builder
	// The agreed summaries only: an issue's title can be changed by
	// anyone with triage access, so it stays out of a build.
	fmt.Fprintf(&b, "## The leaf: #%d\n\n%s\n", n.Number, defuse(n.Summary.Text()))
	if parent != nil {
		fmt.Fprintf(&b, "## Its parent: #%d\n\n%s\n", parent.Number, defuse(parent.Summary.Text()))
	}
	return b.String()
}

// buildPrompt is the implementer's prompt.
func buildPrompt(n *node.Node, parent *interpret.ParentView, cmds []string, findings, review string, merge bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Build #%d\n\n%s", n.Number, brief(n, parent))
	b.WriteString("## Verify commands\n\n")
	if len(cmds) == 0 {
		b.WriteString("None are configured.\n")
	}
	for _, c := range cmds {
		b.WriteString("- `" + c + "`\n")
	}
	if findings != "" {
		fmt.Fprintf(&b, "\n## Findings from the last pass\n\nYour earlier commits are in this checkout. Address each finding.\n\n<findings>\n%s\n</findings>\n", defuse(findings))
	}
	if review != "" {
		fmt.Fprintf(&b, "\n## Review of the pull request\n\nAddress what the reviewers ask, within the agreement.\n\n<review>\n%s\n</review>\n", defuse(review))
	}
	if merge {
		b.WriteString("\n## The base branch moved\n\nIt conflicts with this branch. Merge `refs/heads/target` into the branch and resolve the conflicts.\n")
	}
	return b.String()
}

// verifyPrompt is the verifier's prompt.
// filed are the follow-ups filed from this leaf on earlier passes, which
// it mustn't report again.
func verifyPrompt(n *node.Node, parent *interpret.ParentView, base string, filed []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Verify #%d\n\nThe change is `git diff %s...HEAD`.\n\n%s", n.Number, base, brief(n, parent))
	if len(filed) > 0 {
		b.WriteString("\n## Follow-ups filed already\n\nAn earlier pass on this leaf filed these as issues. Don't return a follow-up for a defect one of them names, however you would word it.\n\n<followups>\n")
		for _, f := range filed {
			b.WriteString("- " + defuse(f) + "\n")
		}
		b.WriteString("</followups>\n")
	}
	return b.String()
}

var ownTag = regexp.MustCompile(`(?i)<(/?(?:issue|findings|review|followups)\b)`)

// defuse keeps text from closing a tag of the prompt's own.
func defuse(text string) string {
	return strings.TrimSpace(ownTag.ReplaceAllString(text, "&lt;$1"))
}
