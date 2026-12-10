package replay

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mertenvg/issuedog/internal/interpret"
	"github.com/mertenvg/issuedog/internal/node"
)

// RawIssue and RawComment are the fields Import reads from GitHub's REST
// lists of a repo's issues and of its issue comments.
type RawIssue struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	User   struct {
		Login string `json:"login"`
	} `json:"user"`
	PullRequest *struct{} `json:"pull_request"`
}

type RawComment struct {
	ID       int64     `json:"id"`
	IssueURL string    `json:"issue_url"`
	Body     string    `json:"body"`
	Created  time.Time `json:"created_at"`
	User     struct {
		Login string `json:"login"`
	} `json:"user"`
}

// EarlierShown is how many comments before the event an imported case
// carries for context.
const EarlierShown = 3

// Import turns v1 threads into cases: one for each comment by an owner that
// directly follows a comment by the App, with the App's comments before it
// as context. v1's own command, when the comment opens with one, labels the
// case: /approve expects approve, and /revise must never be read as one.
// Any other comment is marked for review, as nobody recorded what it meant.
func Import(issues []RawIssue, comments []RawComment, owners []string, app string) []Case {
	byIssue := map[int][]RawComment{}
	for _, c := range comments {
		var n int
		if _, err := fmt.Sscanf(c.IssueURL[strings.LastIndex(c.IssueURL, "/")+1:], "%d", &n); err != nil {
			continue
		}
		byIssue[n] = append(byIssue[n], c)
	}
	var cases []Case
	for _, is := range issues {
		if is.PullRequest != nil {
			continue
		}
		thread := byIssue[is.Number]
		slices.SortFunc(thread, func(a, b RawComment) int { return cmp.Compare(a.ID, b.ID) })
		for i, c := range thread {
			if i == 0 || !slices.Contains(owners, c.User.Login) || thread[i-1].User.Login != app {
				continue
			}
			cs := Case{
				Name:   fmt.Sprintf("#%d comment %d", is.Number, c.ID),
				Source: fmt.Sprintf("v1 thread #%d, comment %d", is.Number, c.ID),
				Node: CaseNode{Number: is.Number, Title: is.Title, Body: is.Body, Author: is.User.Login,
					Role: roleOf(is.User.Login, owners)},
				Summary: &CaseSum{Step: node.Plan, Rev: 1, Agreement: node.Agreement{
					Outcome: "This thread was recorded under issuedog v1. What is up for approval is the proposal in your latest comment above.",
				}},
				Events: []Voice{{ID: node.CommentID(c.ID), By: c.User.Login, Role: "owner", Text: c.Body}},
			}
			for _, e := range thread[max(0, i-EarlierShown):i] {
				v := Voice{By: e.User.Login, Role: roleOf(e.User.Login, owners), Text: e.Body}
				if e.User.Login == app {
					v.By, v.Role = Claude, ""
				}
				cs.Earlier = append(cs.Earlier, v)
			}
			switch first, _, _ := strings.Cut(strings.TrimSpace(c.Body), "\n"); {
			case strings.TrimSpace(first) == "/approve":
				cs.Expect = []interpret.Kind{interpret.Approve}
			case strings.HasPrefix(first, "/revise"):
				cs.Never = []interpret.Kind{interpret.Approve}
			default:
				cs.Review = true
			}
			cases = append(cases, cs)
		}
	}
	return cases
}

func roleOf(login string, owners []string) string {
	if slices.Contains(owners, login) {
		return "owner"
	}
	return "collaborator"
}
