package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cli/go-gh/v2/pkg/api"
	"github.com/sglavoie/deps-handler/pkg/github"
)

type fakeDependencies struct {
	mu    sync.Mutex
	sboms map[string]*github.SBOM
	errs  map[string]error
	calls []string
}

func (f *fakeDependencies) SBOM(_ context.Context, owner, name string) (*github.SBOM, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	repo := owner + "/" + name
	f.calls = append(f.calls, repo)
	if err := f.errs[repo]; err != nil {
		return nil, err
	}
	if s := f.sboms[repo]; s != nil {
		return s, nil
	}
	return nil, errors.New(repo + ": not found")
}

func direct(eco, name, version string) github.SBOMPackage {
	return github.SBOMPackage{Ecosystem: eco, Name: name, Version: version, Direct: true}
}

func useDependencies(t *testing.T, f *fakeDependencies) {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	old := newDependencyClient
	t.Cleanup(func() { newDependencyClient = old })
	newDependencyClient = func() (github.DependencyClient, error) { return f, nil }
}

func driftFixture() *fakeDependencies {
	return &fakeDependencies{sboms: map[string]*github.SBOM{
		"o/web": {Packages: []github.SBOMPackage{direct("npm", "react", "19.1.0"), direct("npm", "lodash", "4.17.21"), direct("githubactions", "actions/checkout", "4.*.*")}},
		"o/api": {Packages: []github.SBOMPackage{direct("npm", "react", "18.3.1"), direct("npm", "lodash", "4.17.21"), direct("golang", "golang.org/x/net", "v0.31.0")}},
		"o/cli": {Packages: []github.SBOMPackage{direct("golang", "golang.org/x/net", "v0.30.0"), direct("githubactions", "actions/checkout", "3d3c42e5aac5ba805825da76410c181273ba90b1")}, Repository: "o/cli-tool"},
	}}
}

func TestDriftTableJSONAndCache(t *testing.T) {
	f := driftFixture()
	useDependencies(t, f)
	cfg := writeConfig(t, "repos:\n  - o/web\n  - o/api\n  - o/cli\n  - repo: o/skipped\n    skip: true\n")
	code, out, stderr := run("drift", "-c", cfg)
	if code != 0 || stderr != "" {
		t.Fatalf("code %d, stderr %q\n%s", code, stderr, out)
	}
	for _, want := range []string{
		"react", "major", "19.1.0", "1 of 2", "19.1.0 ×1 · 18.3.1 ×1",
		"golang.org/x/net", "minor", "v0.31.0",
		"actions/checkout", "unordered", "4.*.* ×1 · 3d3c42e ×1",
		"3 packages drift across 3 repos",
		"dependency graphs: 3 read from GitHub",
		"note: o/cli is now o/cli-tool on GitHub; update the config",
		"see each repo's version: " + commandPrefix + " drift --package npm:react -c " + cfg,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "lodash") || strings.Contains(out, "o/skipped") {
		t.Errorf("aligned or skipped shown:\n%s", out)
	}
	if strings.Index(out, "react") > strings.Index(out, "golang.org/x/net") || strings.Index(out, "golang.org/x/net") > strings.Index(out, "actions/checkout") {
		t.Errorf("not widest drift first:\n%s", out)
	}
	if len(f.calls) != 3 {
		t.Fatalf("calls = %v", f.calls)
	}

	// A second run reads the cache and asks GitHub for nothing.
	code, out, _ = run("drift", "-c", cfg, "--json")
	if code != 0 || len(f.calls) != 3 {
		t.Fatalf("code %d, calls %v", code, f.calls)
	}
	var doc struct {
		Repos []struct {
			Repo      string `json:"repo"`
			Cached    bool   `json:"cached"`
			Packages  int    `json:"packages"`
			RenamedTo string `json:"renamed_to"`
		} `json:"repos"`
		Packages []struct {
			Name     string   `json:"name"`
			Drift    string   `json:"drift"`
			Newest   string   `json:"newest"`
			Behind   []string `json:"behind"`
			Versions []struct {
				Version string   `json:"version"`
				Repos   []string `json:"repos"`
			} `json:"versions"`
		} `json:"packages"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err, out)
	}
	if len(doc.Repos) != 3 || !doc.Repos[0].Cached || doc.Repos[0].Packages != 3 || doc.Repos[2].RenamedTo != "o/cli-tool" {
		t.Errorf("repos = %+v", doc.Repos)
	}
	if len(doc.Packages) != 3 || doc.Packages[0].Name != "react" || doc.Packages[0].Behind[0] != "o/api" || doc.Packages[2].Behind == nil {
		t.Errorf("packages = %+v", doc.Packages)
	}

	if code, _, _ := run("drift", "-c", cfg, "--refresh", "--list"); code != 0 || len(f.calls) != 6 {
		t.Errorf("--refresh: code %d, calls %v", code, f.calls)
	}
	code, out, _ = run("drift", "-c", cfg, "--list", "--all")
	if code != 0 || !strings.Contains(strings.Join(strings.Fields(out), " "), "npm lodash aligned 4.17.21 o/web,o/api") {
		t.Errorf("--list --all:\n%s", out)
	}
}

func TestDriftCountsRenamedRepoOnce(t *testing.T) {
	f := driftFixture()
	f.sboms["O/CLI-tool"] = &github.SBOM{Packages: []github.SBOMPackage{direct("golang", "golang.org/x/net", "v0.31.0")}}
	useDependencies(t, f)
	cfg := writeConfig(t, "repos:\n  - o/cli\n  - O/CLI-tool\n")
	// The old name already has an earlier snapshot in the cache.
	if code, _, stderr := run("drift", "-c", cfg, "--repo", "o/cli"); code != 0 {
		t.Fatal(code, stderr)
	}

	code, out, stderr := run("drift", "-c", cfg, "--package", "go:golang.org/x/net", "--min-repos", "2", "--json")
	var doc struct{ Packages []json.RawMessage }
	if code != 0 || json.Unmarshal([]byte(out), &doc) != nil || len(doc.Packages) != 0 {
		t.Errorf("one repository should fall below --min-repos 2: code %d, %s\n%s", code, stderr, out)
	}

	code, out, stderr = run("drift", "-c", cfg, "--package", "go:golang.org/x/net")
	if code != 0 || !strings.Contains(out, "v0.31.0") || strings.Contains(out, "v0.30.0") ||
		!strings.Contains(out, "across 1 repo") || !strings.Contains(out, "note: o/cli is now o/cli-tool") {
		t.Errorf("expected one repo at its latest version and a rename note: code %d, %s\n%s", code, stderr, out)
	}
}

func TestDriftPackageHintKeepsScope(t *testing.T) {
	f := driftFixture()
	f.sboms["team/api"] = f.sboms["o/api"]
	useDependencies(t, f)
	cfg := writeConfig(t, "repos:\n  - o/web\n  - o/cli\n  - repo: team/api\n    skip: true\n  - other/docs\n")
	code, out, stderr := run("drift", "-c", cfg, "-r", "web", "-r", "cli", "--owner", "o", "--include-skipped", "--transitive")
	want := "see each repo's version: " + commandPrefix + " drift --package githubactions:actions/checkout --repo web --repo cli --owner o --include-skipped --transitive -c " + shellQuote(cfg) + "\n"
	if code != 0 || !strings.HasSuffix(out, want) {
		t.Fatalf("code %d, %s\n%s\nwant final line %q", code, stderr, out, want)
	}
}

func TestDriftPackageBreakdown(t *testing.T) {
	useDependencies(t, driftFixture())
	cfg := writeConfig(t, "repos:\n  - o/web\n  - o/api\n  - o/cli\n")
	code, out, _ := run("drift", "-c", cfg, "-p", "npm:lodash", "--package", "go:golang.org/x/net")
	if code != 0 {
		t.Fatal(code, out)
	}
	for _, want := range []string{"lodash (npm)\n  4.17.21  o/web, o/api", "golang.org/x/net (golang)\n  v0.31.0  o/api\n  v0.30.0  o/cli-tool\n", "1 of the 2 packages shown drifts across 3 repos"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "react") || strings.Contains(out, "see each repo's version") {
		t.Errorf("unrequested package or redundant hint:\n%s", out)
	}
	if code, out, _ := run("drift", "-c", cfg, "-p", "nothing"); code != 0 || !strings.Contains(out, "no matching packages") {
		t.Errorf("code %d:\n%s", code, out)
	}
	if code, out, _ := run("drift", "-c", cfg, "-e", "pypi"); code != 0 || !strings.Contains(out, "no matching packages") {
		t.Errorf("code %d:\n%s", code, out)
	}
	if code, out, _ := run("drift", "-c", cfg, "-r", "web", "-r", "o/api", "-e", "go"); code != 0 || !strings.Contains(out, "no matching packages") {
		t.Errorf("x/net is only in one selected repo: code %d:\n%s", code, out)
	}
}

func TestDriftReportsUnreadableReposAndStopsAtRateLimit(t *testing.T) {
	f := driftFixture()
	limit := &api.HTTPError{StatusCode: http.StatusForbidden, Message: "API rate limit exceeded", Headers: http.Header{}}
	limit.Headers.Set("X-Ratelimit-Remaining", "0")
	limit.Headers.Set("X-Ratelimit-Reset", "9999999999")
	f.errs = map[string]error{"o/api": errors.New("o/api: generate SBOM: HTTP 404 (is the dependency graph enabled?)")}
	useDependencies(t, f)
	cfg := writeConfig(t, "repos:\n  - o/web\n  - o/api\n  - o/cli\n")
	code, out, _ := run("drift", "-c", cfg)
	if code != 1 || !strings.Contains(out, "! o/api: generate SBOM: HTTP 404 (is the dependency graph enabled?)") {
		t.Fatalf("code %d:\n%s", code, out)
	}
	if !strings.Contains(out, "actions/checkout") || !strings.Contains(out, "1 package drifts across 2 repos") {
		t.Errorf("readable repos should still be compared:\n%s", out)
	}

	// Once GitHub refuses a report for its rate limit, no more are asked
	// for. Cached repositories still count.
	f.errs = map[string]error{"o/web": limit, "o/api": limit, "o/cli": limit, "o/x1": limit, "o/x2": limit, "o/x3": limit, "o/x4": limit, "o/x5": limit, "o/x6": limit}
	f.calls = nil
	many := writeConfig(t, "repos:\n  - o/web\n  - o/x1\n  - o/x2\n  - o/x3\n  - o/x4\n  - o/x5\n  - o/x6\n")
	code, out, _ = run("drift", "-c", many)
	if code != 1 || len(f.calls) >= 7 || !strings.Contains(out, "rate limit was reached") {
		t.Fatalf("code %d, calls %v:\n%s", code, f.calls, out)
	}
}

func TestDriftUsageErrors(t *testing.T) {
	useDependencies(t, driftFixture())
	cfg := writeConfig(t, "repos:\n  - o/web\n  - repo: o/skipped\n    skip: true\n")
	for _, args := range [][]string{
		{"--min-repos", "0"}, {"-p", ""}, {"-p", "npm:"}, {"-e", ""}, {"-r", "nope"}, {"--json", "--list"}, {"extra"},
	} {
		if code, _, stderr := run(append([]string{"drift", "-c", cfg}, args...)...); code != 2 {
			t.Errorf("%v: code %d, %s", args, code, stderr)
		}
	}
	f := driftFixture()
	useDependencies(t, f)
	if code, out, _ := run("drift", "-c", cfg, "-r", "o/skipped"); code != 1 || len(f.calls) != 1 || f.calls[0] != "o/skipped" || !strings.Contains(out, "! o/skipped: not found") {
		t.Errorf("naming a skipped repo should select it: %d, %v\n%s", code, f.calls, out)
	}
}

func TestDriftCacheSurvivesCorruptionAndSaves(t *testing.T) {
	f := driftFixture()
	useDependencies(t, f)
	path := filepath.Join(os.Getenv("XDG_CACHE_HOME"), "deps-handler", "drift-sboms.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := writeConfig(t, "repos:\n  - o/web\n  - o/api\n")
	if code, _, stderr := run("drift", "-c", cfg); code != 0 || stderr != "" {
		t.Fatalf("code %d, %q", code, stderr)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), `"repo":"o/web"`) {
		t.Fatalf("cache = %s, %v", data, err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Errorf("cache mode %v", info.Mode().Perm())
	}
}
