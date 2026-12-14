package github

import (
	"context"
	"errors"
	"fmt"
)

// CoverageClient reads what a Dependabot coverage audit needs of a
// repository's default branch: its files and the text of a few of them.
type CoverageClient interface {
	DefaultTree(ctx context.Context, owner, name string) (*Tree, error)
	// FileText is as Client's.
	FileText(ctx context.Context, owner, name, path string) ([]byte, error)
}

// Tree lists the files of a repository's default branch.
type Tree struct {
	Branch string
	// Paths are the files, relative to the repository root.
	Paths []string
	// Truncated is set when GitHub listed only part of a very large tree.
	Truncated bool
}

// NewCoverageClient builds a github.com client from the gh CLI's stored
// credentials or GH_TOKEN, as New does.
func NewCoverageClient() (CoverageClient, error) {
	opts, err := githubComOptions()
	if err != nil {
		return nil, err
	}
	c, err := newClient(opts)
	if err != nil {
		return nil, fmt.Errorf("github auth (run `gh auth login`): %w", err)
	}
	return c, nil
}

const defaultTreeQuery = `
query($owner: String!, $name: String!) {
  repository(owner: $owner, name: $name) {
    defaultBranchRef { name target { ... on Commit { tree { oid } } } }
  }
}`

// DefaultTree lists the default branch's files. A repository with no
// commits has an empty tree.
func (c *client) DefaultTree(ctx context.Context, owner, name string) (*Tree, error) {
	repo := owner + "/" + name
	var resp struct {
		Repository *struct {
			DefaultBranchRef *struct {
				Name   string
				Target struct{ Tree struct{ Oid string } }
			}
		}
	}
	if err := c.gql.DoWithContext(ctx, defaultTreeQuery, map[string]any{"owner": owner, "name": name}, &resp); err != nil {
		if repoNotFound(err) {
			return nil, fmt.Errorf("%s: not found, or not visible to this login", repo)
		}
		return nil, fmt.Errorf("%s: %w", repo, c.withReset(ctx, err))
	}
	if resp.Repository == nil {
		return nil, fmt.Errorf("%s: not found, or not visible to this login", repo)
	}
	ref := resp.Repository.DefaultBranchRef
	if ref == nil {
		return &Tree{}, nil
	}
	if ref.Target.Tree.Oid == "" {
		return nil, fmt.Errorf("%s: default branch %s has no readable tree", repo, ref.Name)
	}
	var tree struct {
		Truncated bool
		Tree      []struct{ Path, Type string }
	}
	if err := c.rest.DoWithContext(ctx, "GET", fmt.Sprintf("repos/%s/%s/git/trees/%s?recursive=1", owner, name, ref.Target.Tree.Oid), nil, &tree); err != nil {
		return nil, fmt.Errorf("%s: list files: %w", repo, err)
	}
	if tree.Tree == nil {
		return nil, errors.New(repo + ": list files: incomplete response")
	}
	t := &Tree{Branch: ref.Name, Truncated: tree.Truncated}
	for _, e := range tree.Tree {
		if e.Type == "blob" {
			t.Paths = append(t.Paths, e.Path)
		}
	}
	return t, nil
}
