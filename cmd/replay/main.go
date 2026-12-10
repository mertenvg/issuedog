// Command replay runs recorded threads through the v2 interpreter
// (docs/v2/build-order.md, The replay harness).
//
//	replay run -cases DIR [-model M] [-parallel N] [-limit N]
//	replay import -issues issues.json -comments comments.json -owner LOGIN -app LOGIN -out cases.json
//
// run exits 1 when the gate doesn't hold: a false approval, or a run that
// failed. import turns GitHub's REST lists of a repo's issues and issue
// comments into cases.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/replay"
)

func main() {
	stop := logr.AddWriter(os.Stdout, logr.WithFilter(logr.All))
	code, err := run(os.Args[1:])
	if err != nil {
		logr.Errorf("replay: %v", err)
		code = 2
	}
	logr.Wait()
	stop()
	os.Exit(code)
}

func run(args []string) (int, error) {
	if len(args) == 0 {
		return 2, fmt.Errorf("want a command: run or import")
	}
	switch args[0] {
	case "run":
		return runCases(args[1:])
	case "import":
		return 0, importCases(args[1:])
	}
	return 2, fmt.Errorf("unknown command %q", args[0])
}

func runCases(args []string) (int, error) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	dir := fs.String("cases", "internal/replay/testdata", "directory of case files")
	model := fs.String("model", "", "model for the runs; empty leaves it to claude")
	parallel := fs.Int("parallel", 4, "runs at a time")
	limit := fs.Int("limit", 0, "run only the first N cases; 0 runs all")
	if err := fs.Parse(args); err != nil {
		return 2, fmt.Errorf("parse flags: %w", err)
	}
	cases, err := replay.Load(*dir)
	if err != nil {
		return 2, err
	}
	if *limit > 0 && *limit < len(cases) {
		cases = cases[:*limit]
	}
	rep := replay.Run(context.Background(), cases, replay.CLI{Model: *model}, *parallel, time.Now())
	for _, r := range rep.Results {
		line := fmt.Sprintf("%-14s %-8s %s", r.Verdict, r.Decision.Decision, r.Case.Name)
		switch r.Verdict {
		case replay.Pass:
			logr.Infof("%s", line)
		case replay.Invalid:
			logr.Errorf("%s: %v", line, r.Err)
		default:
			logr.Warnf("%s: understood %q, reply %q", line, r.Decision.Understood, oneLine(r.Decision.Reply))
		}
	}
	logr.Infof("%d cases: %d pass, %d false approvals, %d wrong, %d mismatches, %d to review, %d invalid",
		len(rep.Results), rep.Count(replay.Pass), rep.Count(replay.FalseApproval), rep.Count(replay.Wrong),
		rep.Count(replay.Mismatch), rep.Count(replay.ToReview), rep.Count(replay.Invalid))
	if !rep.GateHolds() {
		return 1, nil
	}
	return 0, nil
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

func importCases(args []string) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	issuesPath := fs.String("issues", "", "JSON array of the repo's issues")
	commentsPath := fs.String("comments", "", "JSON array of the repo's issue comments")
	owner := fs.String("owner", "", "comma-separated logins of the repo's owners")
	app := fs.String("app", "", "the App's login, such as issuedog[bot]")
	out := fs.String("out", "", "file to write the cases to")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}
	if *issuesPath == "" || *commentsPath == "" || *owner == "" || *app == "" || *out == "" {
		return fmt.Errorf("import needs -issues, -comments, -owner, -app and -out")
	}
	var issues []replay.RawIssue
	if err := readJSON(*issuesPath, &issues); err != nil {
		return err
	}
	var comments []replay.RawComment
	if err := readJSON(*commentsPath, &comments); err != nil {
		return err
	}
	cases := replay.Import(issues, comments, strings.Split(*owner, ","), *app)
	raw, err := json.MarshalIndent(cases, "", " ")
	if err != nil {
		return fmt.Errorf("write cases: %w", err)
	}
	if err := os.WriteFile(*out, raw, 0o644); err != nil {
		return fmt.Errorf("write cases: %w", err)
	}
	logr.Infof("wrote %d cases to %s", len(cases), *out)
	return nil
}

func readJSON(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}
