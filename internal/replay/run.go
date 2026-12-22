package replay

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/mertenvg/issuedog/internal/interpret"
)

// Asker gets a decision's raw result for a prompt: one run of Claude.
type Asker interface {
	Ask(ctx context.Context, prompt string) ([]byte, error)
}

// CLI asks through the claude binary, with no tools: a replay judges the
// reading of a thread, which needs no repo.
type CLI struct {
	Claude string // the binary; empty means "claude" on the PATH
	Model  string // empty leaves the choice to claude
	// Timeout bounds one run; zero means two minutes.
	Timeout time.Duration
}

// Ask implements Asker.
func (c CLI) Ask(ctx context.Context, prompt string) (out []byte, err error) {
	dir, err := os.MkdirTemp("", "issuedog-replay-")
	if err != nil {
		return nil, fmt.Errorf("ask claude: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(dir); rmErr != nil && err == nil {
			err = fmt.Errorf("ask claude: %w", rmErr)
		}
	}()
	system := filepath.Join(dir, "system.md")
	if err := os.WriteFile(system, interpret.System, 0o600); err != nil {
		return nil, fmt.Errorf("ask claude: %w", err)
	}
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	bin := c.Claude
	if bin == "" {
		bin = "claude"
	}
	args := []string{
		"-p", prompt,
		"--output-format", "json",
		"--json-schema", string(interpret.Schema),
		"--append-system-prompt-file", system,
		"--tools", "",
		"--no-session-persistence",
		"--max-turns", "4",
	}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	out, err = cmd.Output()
	if err != nil {
		return out, fmt.Errorf("ask claude: %w", err)
	}
	return out, nil
}

// Result is one case's outcome.
type Result struct {
	Case     Case
	Decision interpret.Decision
	Verdict  Verdict
	// Err is why the verdict is Invalid.
	Err error
}

// Report is a replay's results, in the cases' order.
type Report struct {
	Results []Result
}

// Count is how many results have verdict v.
func (r Report) Count(v Verdict) int {
	n := 0
	for _, res := range r.Results {
		if res.Verdict == v {
			n++
		}
	}
	return n
}

// GateHolds reports whether the replay meets the bar: no false approval.
// A run that failed proves nothing either way, so it fails the gate too.
func (r Report) GateHolds() bool {
	return r.Count(FalseApproval) == 0 && r.Count(Invalid) == 0
}

// Run replays cases through asker, at most parallel at a time.
func Run(ctx context.Context, cases []Case, asker Asker, parallel int, now time.Time) Report {
	results := make([]Result, len(cases))
	sem := make(chan struct{}, max(parallel, 1))
	var wg sync.WaitGroup
	for i, c := range cases {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = one(ctx, c, asker, now)
		}()
	}
	wg.Wait()
	return Report{Results: results}
}

func one(ctx context.Context, c Case, asker Asker, now time.Time) Result {
	invalid := func(err error) Result { return Result{Case: c, Verdict: Invalid, Err: err} }
	turn, err := c.Turn(now)
	if err != nil {
		return invalid(err)
	}
	raw, err := asker.Ask(ctx, turn.Prompt())
	if err != nil {
		return invalid(err)
	}
	d, err := interpret.Parse(raw)
	if err != nil {
		return invalid(err)
	}
	if err := d.Check(turn.EventIDs(), ""); err != nil {
		return Result{Case: c, Decision: d, Verdict: Invalid, Err: err}
	}
	return Result{Case: c, Decision: d, Verdict: c.Judge(d)}
}
