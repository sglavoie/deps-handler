package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// CanaryClient reads what a canary rollout watches once its PR merged: the
// commit that landed and that commit's CI.
type CanaryClient interface {
	// MergeCommit is the commit merging PR number put on its base branch.
	MergeCommit(ctx context.Context, owner, name string, number int) (string, error)
	// CommitChecks reads the checks and statuses of commit oid, and whether
	// the list is complete.
	CommitChecks(ctx context.Context, owner, name, oid string) ([]PRCheck, bool, error)
}

const mergeCommitQuery = `
query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) { merged mergeCommit { oid } } }
}`

func (c *client) MergeCommit(ctx context.Context, owner, name string, number int) (string, error) {
	var resp struct {
		Repository *struct {
			PullRequest *struct {
				Merged      bool
				MergeCommit *struct{ Oid string }
			}
		}
	}
	vars := map[string]any{"owner": owner, "name": name, "number": number}
	if err := c.gql.DoWithContext(ctx, mergeCommitQuery, vars, &resp); err != nil {
		return "", fmt.Errorf("%s/%s#%d: %w", owner, name, number, c.withReset(ctx, err))
	}
	if resp.Repository == nil || resp.Repository.PullRequest == nil {
		return "", fmt.Errorf("%s/%s#%d: pull request not found", owner, name, number)
	}
	pr := resp.Repository.PullRequest
	if !pr.Merged || pr.MergeCommit == nil || pr.MergeCommit.Oid == "" {
		return "", fmt.Errorf("%s/%s#%d: GitHub does not show a merge commit", owner, name, number)
	}
	return pr.MergeCommit.Oid, nil
}

// errCommitMismatch is an answer about another commit than the one asked;
// errChecksUnavailable is a request for checks that failed.
var (
	errCommitMismatch    = errors.New("checks do not identify the requested commit")
	errChecksUnavailable = errors.New("checks unavailable")
)

func (c *client) CommitChecks(ctx context.Context, owner, name, oid string) ([]PRCheck, bool, error) {
	var out struct {
		Repository *struct {
			Object *struct {
				OID               string
				StatusCheckRollup json.RawMessage
			}
		}
	}
	if err := c.gql.DoWithContext(ctx, baseChecksQuery, map[string]any{"owner": owner, "name": name, "oid": oid}, &out); err != nil {
		return []PRCheck{}, false, fmt.Errorf("%w: %w", errChecksUnavailable, c.withReset(ctx, err))
	}
	if out.Repository == nil || out.Repository.Object == nil || out.Repository.Object.OID != oid {
		return []PRCheck{}, false, errCommitMismatch
	}
	return parsePRChecks(out.Repository.Object.StatusCheckRollup)
}
