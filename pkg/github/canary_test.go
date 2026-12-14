package github

import (
	"context"
	"testing"

	"github.com/cli/go-gh/v2/pkg/api"
)

func cannedClient(t *testing.T, body string) *client {
	t.Helper()
	gql, err := api.NewGraphQLClient(api.ClientOptions{Host: "github.com", AuthToken: "x", Transport: canned(body)})
	if err != nil {
		t.Fatal(err)
	}
	return &client{gql: gql}
}

func TestMergeCommit(t *testing.T) {
	c := cannedClient(t, `{"data":{"repository":{"pullRequest":{"merged":true,"mergeCommit":{"oid":"abc"}}}}}`)
	if oid, err := c.MergeCommit(context.Background(), "o", "r", 5); err != nil || oid != "abc" {
		t.Errorf("got %q, %v", oid, err)
	}
	// An open PR's mergeCommit is GitHub's test merge, not a landed commit.
	c = cannedClient(t, `{"data":{"repository":{"pullRequest":{"merged":false,"mergeCommit":{"oid":"test"}}}}}`)
	if oid, err := c.MergeCommit(context.Background(), "o", "r", 5); err == nil {
		t.Errorf("unmerged PR gave %q", oid)
	}
}

func TestCommitChecks(t *testing.T) {
	c := cannedClient(t, `{"data":{"repository":{"object":{"oid":"abc","statusCheckRollup":{"contexts":{"totalCount":1,"nodes":[
		{"__typename":"CheckRun","name":"test","status":"COMPLETED","conclusion":"SUCCESS"}]}}}}}}`)
	checks, complete, err := c.CommitChecks(context.Background(), "o", "r", "abc")
	if err != nil || !complete || len(checks) != 1 || checks[0].State != CheckPassed {
		t.Errorf("got %+v %v %v", checks, complete, err)
	}
	// Checks of another commit, as a branch tip would give, are refused.
	if _, _, err := c.CommitChecks(context.Background(), "o", "r", "def"); err == nil {
		t.Error("checks of another commit accepted")
	}
	// No rollup yet: a complete, empty list, which the canary does not take
	// as a pass.
	c = cannedClient(t, `{"data":{"repository":{"object":{"oid":"abc","statusCheckRollup":null}}}}`)
	if checks, complete, err := c.CommitChecks(context.Background(), "o", "r", "abc"); err != nil || !complete || len(checks) != 0 {
		t.Errorf("got %+v %v %v", checks, complete, err)
	}
}
