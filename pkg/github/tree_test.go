package github

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cli/go-gh/v2/pkg/api"
)

func TestDefaultTree(t *testing.T) {
	rt := &routes{bodies: map[string]string{}, answers: map[string]*http.Response{
		"GET /repos/o/r/git/trees/abc123": reply(200, `{"truncated": true, "tree": [
			{"path": "apps", "type": "tree"}, {"path": "apps/admin/package.json", "type": "blob"}, {"path": "package.json", "type": "blob"}]}`),
	}}
	c := restClient(t, rt)
	gql, err := api.NewGraphQLClient(api.ClientOptions{Host: "github.com", AuthToken: "x", Transport: canned(
		`{"data": {"repository": {"defaultBranchRef": {"name": "main", "target": {"tree": {"oid": "abc123"}}}}}}`)})
	if err != nil {
		t.Fatal(err)
	}
	c.gql = gql
	tree, err := c.DefaultTree(context.Background(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if tree.Branch != "main" || !tree.Truncated || !slices.Equal(tree.Paths, []string{"apps/admin/package.json", "package.json"}) {
		t.Errorf("tree %+v", tree)
	}

	for body, want := range map[string]string{
		`{"data": {"repository": null}}`:                       "not found",
		`{"data": {"repository": {"defaultBranchRef": null}}}`: "",
	} {
		gql, _ := api.NewGraphQLClient(api.ClientOptions{Host: "github.com", AuthToken: "x", Transport: canned(body)})
		c.gql = gql
		tree, err := c.DefaultTree(context.Background(), "o", "r")
		if want == "" && (err != nil || len(tree.Paths) != 0) || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %+v, %v", body, tree, err)
		}
	}
}
