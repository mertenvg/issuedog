package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	gogithub "github.com/google/go-github/v92/github"
)

// ErrTagExists is wrapped by the error of a tag created under a name the
// repo has a tag of already, by CreateTag and every forge's Tag alike, so a
// caller can tell it from any other failure.
var ErrTagExists = errors.New("a tag with that name exists already")

// tagExists reports whether err, with resp, is GitHub's answer to a ref
// created under a name the repo has already: a 422 "Reference already
// exists".
func tagExists(resp *gogithub.Response, err error) bool {
	var er *gogithub.ErrorResponse
	return resp != nil && resp.StatusCode == http.StatusUnprocessableEntity && errors.As(err, &er) && er.Message == "Reference already exists"
}

// CreateTag creates the lightweight tag name of owner/repo on commit sha,
// as the App, with POST /repos/{owner}/{repo}/git/refs of refs/tags/{name}.
// A name the repo has a tag of already, at sha or elsewhere, wraps
// ErrTagExists, beside GitHub's *gogithub.ErrorResponse, and moves nothing.
func (c *Client) CreateTag(ctx context.Context, owner, repo, name, sha string) error {
	_, resp, err := c.Git.CreateRef(ctx, owner, repo, gogithub.CreateRef{Ref: "refs/tags/" + name, SHA: sha})
	switch {
	case err != nil && tagExists(resp, err):
		return fmt.Errorf("tag %s of %s/%s at %s: %w: %w", name, owner, repo, sha, ErrTagExists, err)
	case err != nil:
		return fmt.Errorf("tag %s of %s/%s at %s: %w", name, owner, repo, sha, err)
	}
	return nil
}
