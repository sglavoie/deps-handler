package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sglavoie/deps-handler/pkg/github"
)

// fakeTrees answers coverage reads from file maps; a repository it has
// no files for cannot be read.
type fakeTrees map[string]map[string]string

func (f fakeTrees) DefaultTree(_ context.Context, owner, name string) (*github.Tree, error) {
	files, ok := f[owner+"/"+name]
	if !ok {
		return nil, errors.New(owner + "/" + name + ": not found, or not visible to this login")
	}
	t := &github.Tree{Branch: "main"}
	for p := range files {
		t.Paths = append(t.Paths, p)
	}
	slices.Sort(t.Paths)
	return t, nil
}

func (f fakeTrees) FileText(_ context.Context, owner, name, path string) ([]byte, error) {
	text, ok := f[owner+"/"+name][path]
	if !ok {
		return nil, nil
	}
	return []byte(text), nil
}

func useTrees(t *testing.T, f fakeTrees) {
	t.Helper()
	old := newCoverageClient
	t.Cleanup(func() { newCoverageClient = old })
	newCoverageClient = func() (github.CoverageClient, error) { return f, nil }
}

func coverageFixture() fakeTrees {
	return fakeTrees{
		"o/web": {
			".github/dependabot.yml":   "version: 2\nupdates:\n  - package-ecosystem: npm\n    directory: /\n",
			".github/workflows/ci.yml": "",
			"package.json":             `{"workspaces": ["packages/*"]}`,
			"packages/ui/package.json": "{}",
			"apps/admin/package.json":  "{}",
		},
		"o/bare":   {"go.mod": ""},
		"o/broken": {".github/dependabot.yml": "version: 2\nupdates: {", "go.mod": ""},
	}
}

// One repository cannot be read and another's config cannot be parsed:
// both are reported apart from the gaps, the others are still audited, and
// the command exits 1.
func TestCoveragePartialFailure(t *testing.T) {
	useTrees(t, coverageFixture())
	cfg := writeConfig(t, "repos:\n  - o/web\n  - o/gone\n  - o/broken\n  - o/bare\n")
	code, out, _ := run("coverage", "-c", cfg)
	if code != 1 {
		t.Fatalf("code %d\n%s", code, out)
	}
	for _, want := range []string{
		"o/web", "/apps/admin", "Missing", "with 1 workspace member",
		"o/web: add under updates: in .github/dependabot.yml",
		"  - package-ecosystem: npm\n    directory: /apps/admin\n",
		"o/bare: no Dependabot config; create .github/dependabot.yml\n\nversion: 2\n",
		"1 of 4 projects covered across 2 repos · 3 missing",
		"! o/gone: not found, or not visible to this login",
		"! o/broken: .github/dependabot.yml: cannot parse",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "/packages/ui") {
		t.Errorf("workspace member listed:\n%s", out)
	}

	code, out, stderr := run("coverage", "-c", cfg, "--list", "--repo", "web", "--repo", "gone")
	if code != 1 || !strings.Contains(out, "o/web       npm             /apps/admin  Missing") || !strings.Contains(stderr, "o/gone: not found") {
		t.Errorf("list: code %d\n%s\n%s", code, out, stderr)
	}
}

func TestCoverageJSON(t *testing.T) {
	useTrees(t, coverageFixture())
	cfg := writeConfig(t, "repos:\n  - o/web\n  - o/broken\n  - o/bare\n")
	code, out, _ := run("coverage", "-c", cfg, "--json")
	var doc struct {
		Repos []struct {
			Repo       string
			Config     *string
			Error      string
			Projects   []struct{ Ecosystem, Directory, Coverage string }
			Suggestion *struct {
				Path   string
				Append bool
				YAML   string
			}
		}
		Summary map[string]int
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 1 || len(doc.Repos) != 3 {
		t.Fatalf("code %d, %v\n%s", code, err, out)
	}
	web, broken, bare := doc.Repos[0], doc.Repos[1], doc.Repos[2]
	if *web.Config != ".github/dependabot.yml" || len(web.Projects) != 3 || web.Suggestion == nil || !web.Suggestion.Append {
		t.Errorf("web %+v", web)
	}
	if broken.Error == "" || len(broken.Projects) != 0 || broken.Projects == nil {
		t.Errorf("broken %+v", broken)
	}
	if bare.Config != nil || bare.Suggestion == nil || bare.Suggestion.Append {
		t.Errorf("bare %+v", bare)
	}
	if doc.Summary["covered"] != 1 || doc.Summary["missing"] != 3 || doc.Summary["errors"] != 1 {
		t.Errorf("summary %v", doc.Summary)
	}
}

// Gaps alone are a successful audit.
func TestCoverageGapsExitZero(t *testing.T) {
	useTrees(t, coverageFixture())
	cfg := writeConfig(t, "repos:\n  - o/web\n")
	if code, out, stderr := run("coverage", "-c", cfg); code != 0 || stderr != "" {
		t.Errorf("code %d, %s\n%s", code, stderr, out)
	}
}
