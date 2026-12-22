package work

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/mertenvg/issuedog/internal/agent"
	"github.com/mertenvg/issuedog/internal/config"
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

// VerifyAppSchema is the verifier's result schema for a repo with an app:
// VerifySchema with the flows it went through in the app's browser.
var VerifyAppSchema []byte

// flowsSchema is the property VerifyAppSchema adds: each flow's name,
// whether it passed, and its screenshot under .issuedog/screenshots/,
// named after it in lowercase words joined by hyphens.
const flowsSchema = `{
  "type": "array",
  "items": {
    "type": "object",
    "required": ["name", "passed", "screenshot"],
    "additionalProperties": false,
    "properties": {
      "name": { "type": "string", "pattern": "^[^\\r\\n]*\\S[^\\r\\n]*$" },
      "passed": { "type": "boolean" },
      "screenshot": { "type": "string", "pattern": "^\\.issuedog/screenshots/[a-z0-9]+(-[a-z0-9]+)*\\.png$" }
    }
  }
}`

func init() {
	var s map[string]any
	if err := json.Unmarshal(VerifySchema, &s); err != nil {
		panic(fmt.Sprintf("verify.json: %v", err))
	}
	s["properties"].(map[string]any)["flows"] = json.RawMessage(flowsSchema)
	out, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		panic(fmt.Sprintf("the verify schema with flows: %v", err))
	}
	VerifyAppSchema = out
}

// Report is what the implementer returns.
type Report struct {
	What    string `json:"what"`
	Notes   string `json:"notes,omitempty"`
	Blocked string `json:"blocked,omitempty"`
	// Needs are the issues of this repo, as #N, whose work the base
	// branch lacks and the leaf needs merged first.
	Needs []string `json:"needs,omitempty"`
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
	// Attention are the changed files no attention rule names whose change
	// deserves a closer look; they never block.
	Attention []Look `json:"attention,omitempty"`
	// Flows are the flows it went through in the app's browser, for a
	// repo with an app.
	Flows []Flow `json:"flows,omitempty"`
}

// Flow is one flow the verifier went through in the app's browser, with
// the path of its screenshot in the verifier's checkout.
type Flow struct {
	Name       string `json:"name"`
	Passed     bool   `json:"passed"`
	Screenshot string `json:"screenshot"`
}

// Look is a changed file the verifier says deserves a closer look, with
// why in one line, and the line of the file at the head it points at, or 0
// (docs/work.md, Verifying a leaf).
type Look struct {
	Path string `json:"path"`
	Why  string `json:"why"`
	Line int    `json:"line,omitempty"`
}

// Followup is a defect the verifier found that doesn't block the leaf
// (docs/failures.md, Follow-ups).
type Followup struct {
	Title    string   `json:"title"`
	Outcome  string   `json:"outcome"`
	DoneWhen []string `json:"done_when,omitempty"`
}

// Blocking are the verdict's reasons the leaf can't go on: its blocking
// findings, its unmet done-when items and the flows that didn't pass. A
// flow from the leaf's outcome that doesn't work is the outcome not met,
// which blocks as an unmet done-when item does. A verdict that says it
// doesn't pass and names no reason still blocks.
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
	for _, f := range v.Flows {
		if !f.Passed {
			out = append(out, fmt.Sprintf("The flow %q didn't pass; its screenshot is `%s`.", strings.TrimSpace(f.Name), f.Screenshot))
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
// it mustn't report again. appURL is where the repo's app runs, for the
// flow check in its browser; "" leaves that section out. rules are the
// config's attention rules, which the verifier's own attention items add to.
func verifyPrompt(n *node.Node, parent *interpret.ParentView, base string, filed []string, appURL string, rules []config.AttentionRule) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Verify #%d\n\nThe change is `git diff %s...HEAD`.\n\n%s", n.Number, base, brief(n, parent))
	if appURL != "" {
		fmt.Fprintf(&b, "\n## The app\n\n"+
			"The app is running from this checkout at %s. You have a browser to use it with: the tools of the `playwright` MCP server. The browser reaches only this machine's loopback.\n\n"+
			"Go through each flow the leaf's outcome describes in the browser, as a user would. When the outcome describes none, check that the start page at %[1]s renders, as the flow `start page`.\n"+
			"Before each screenshot, wait until the page has settled: it has loaded, nothing on it is still moving or loading, and what the flow ends on shows.\n"+
			"Save one screenshot per flow, of where the flow ends, as `.issuedog/screenshots/<flow>.png`, where `<flow>` is the flow's name in lowercase words joined by hyphens: `start-page.png` for the start page. Give the browser's screenshot tool only the file name, `<flow>.png`: it saves under `.issuedog/screenshots/` in this checkout. These screenshots are the only files you write.\n"+
			"Return each flow in `flows`, with its `name`, whether it `passed`, and its path, `.issuedog/screenshots/<flow>.png`, as its `screenshot`. When a flow didn't pass, say in `findings` what went wrong.\n",
			appURL)
	}
	b.WriteString("\n## Attention\n\n")
	if len(rules) == 0 {
		b.WriteString("The repo has no attention rules.\n")
	} else {
		b.WriteString("The repo's attention rules name the paths whose changes deserve a closer look, CODEOWNERS-style, with why. The daemon comments on each changed file they name already:\n\n")
		for _, r := range rules {
			paths := make([]string, len(r.Paths))
			for i, p := range r.Paths {
				paths[i] = "`" + p + "`"
			}
			b.WriteString("- " + strings.Join(paths, ", ") + ": " + defuse(r.Why) + "\n")
		}
	}
	b.WriteString("\nReturn in `attention` each changed file whose change deserves a closer look from the person who approves it and that no rule names: its `path`, `why` in one line, and, when you point at one, the `line` in the file at HEAD. " +
		"The daemon comments on the pull request with each, on that line when the diff adds or changes it, else on the file. " +
		"These never block: what blocks goes in `findings`. Leave `attention` out when nothing deserves it.\n")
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
