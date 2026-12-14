package cmd

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sglavoie/deps-handler/internal/testutil"
	"github.com/sglavoie/deps-handler/pkg/github"
)

// bump is a Dependabot commit message updating each "name@version".
func bump(group string, deps ...string) string {
	var b strings.Builder
	b.WriteString("Bump things\n\n---\nupdated-dependencies:\n")
	for _, d := range deps {
		name, version, _ := strings.Cut(d, "@")
		fmt.Fprintf(&b, "- dependency-name: %s\n  dependency-version: %s\n  dependency-type: direct:production\n  update-type: version-update:semver-major\n", name, version)
		if group != "" {
			fmt.Fprintf(&b, "  dependency-group: %s\n", group)
		}
	}
	b.WriteString("...\n\nSigned-off-by: dependabot[bot] <support@github.com>")
	return b.String()
}

const npmRoot = "version: 2\nupdates:\n  - package-ecosystem: npm\n    directory: /\n    schedule: {interval: weekly}\n"

// explainFixture is the example of the handoff: one repository per
// reason, a monorepo whose uncovered app does not use react, and one whose
// PRs cannot be read.
func explainFixture(t *testing.T) string {
	t.Helper()
	react := func(v string) *github.SBOM {
		return &github.SBOM{Packages: []github.SBOMPackage{direct("npm", "react", v), direct("npm", "lodash", "4.17.21")}}
	}
	useDependencies(t, &fakeDependencies{sboms: map[string]*github.SBOM{
		"acme/web": react("19.0.0"), "acme/admin": react("18.3.1"), "acme/api": react("18.3.1"),
		"acme/dashboard": react("18.2.0"), "acme/docs": react("17.0.2"), "acme/tools": react("18.3.1"),
		"acme/broken": react("18.3.1"),
	}})

	opened := testutil.Fetched.Add(-12 * 24 * time.Hour)
	grouped := github.PullRequest{
		Number: 142, URL: "https://github.com/acme/api/pull/142", CreatedAt: opened, HeadOID: "h", ChecksOID: "h",
		HeadRef: "dependabot/npm_and_yarn/frontend-1a2b3c", Mergeable: "MERGEABLE",
		Commits: []github.Commit{{OID: "h", Message: bump("frontend", "react@19.0.0", "react-dom@19.0.0")}},
		Checks: []github.Check{
			{Name: "build", State: github.CheckPassed},
			{Name: "typecheck", State: github.CheckFailed, At: testutil.Fetched.Add(-3 * 24 * time.Hour)},
		},
	}
	other := testutil.PR(7, "lodash:patch")
	other.HeadRef = "dependabot/npm_and_yarn/lodash-4.17.22"
	clean := map[string]*github.Repo{}
	for _, r := range []string{"acme/web", "acme/admin", "acme/dashboard", "acme/docs", "acme/tools"} {
		clean[r] = testutil.Repo(other)
	}
	clean["acme/api"] = testutil.Repo(grouped)
	useClient(t, &fakeClient{repos: clean})

	useTrees(t, fakeTrees{
		"acme/web":   {".github/dependabot.yml": npmRoot, "package.json": "{}"},
		"acme/tools": {".github/dependabot.yml": npmRoot, "package.json": `{"dependencies": {"react": "^18"}}`},
		"acme/admin": {
			".github/dependabot.yml": npmRoot + "    ignore:\n      - dependency-name: react\n        update-types: [\"version-update:semver-major\"]\n",
			"package.json":           `{"dependencies": {"react": "^18"}}`,
		},
		"acme/dashboard": {
			// A covered app that does not use react beside the disabled one
			// that does: only the manifests tell them apart.
			".github/dependabot.yml":      "version: 2\nupdates:\n  - package-ecosystem: npm\n    directory: /apps/dashboard\n    open-pull-requests-limit: 0\n  - package-ecosystem: npm\n    directory: /apps/site\n",
			"apps/dashboard/package.json": `{"dependencies": {"react": "18.2.0"}}`,
			"apps/site/package.json":      `{"dependencies": {"lodash": "4"}}`,
		},
		"acme/docs": {
			".github/dependabot.yml":   "version: 2\nupdates:\n  - package-ecosystem: npm\n    directory: /apps/web\n",
			"apps/web/package.json":    `{"dependencies": {"lodash": "4"}}`,
			"docs/package.json":        `{"devDependencies": {"react": "17.0.2"}}`,
			".github/workflows/ci.yml": "",
		},
		"acme/broken": {".github/dependabot.yml": npmRoot, "package.json": "{}"},
	})
	return writeConfig(t, "repos:\n  - acme/web\n  - acme/admin\n  - acme/api\n  - acme/dashboard\n  - acme/docs\n  - acme/tools\n  - acme/broken\n")
}

func rowOf(out, repo string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, " "+repo+" ") {
			return line
		}
	}
	return ""
}

func TestDriftExplainPackage(t *testing.T) {
	cfg := explainFixture(t)
	code, out, stderr := run("drift", "-c", cfg, "--package", "npm:react", "--explain")
	if code != 1 || stderr != "" {
		t.Fatalf("code %d, stderr %q\n%s", code, stderr, out)
	}
	for repo, want := range map[string]string{
		"acme/web":       "Newest among selected repos",
		"acme/admin":     "Major updates ignored for react in .github/dependabot.yml",
		"acme/api":       "PR #142 to 19.0.0 open 12 days, typecheck failing for 3 days",
		"acme/dashboard": "Version updates disabled for /apps/dashboard (updates[0])",
		"acme/docs":      "No matching Dependabot rule for /docs",
		"acme/tools":     "Unknown — covered by updates[0] for /, no matching open PR",
		"acme/broken":    "Unknown — covered by updates[0] for /, open PRs could not be read",
	} {
		if row := rowOf(out, repo); !strings.Contains(row, want) {
			t.Errorf("%s: want %q in %q\n%s", repo, want, row, out)
		}
	}
	for _, want := range []string{
		"react (npm) · newest 19.0.0 · major drift",
		"6 repos behind explained: 1 open PR · 1 ignored · 1 disabled · 1 no rule · 2 unknown",
		"! acme/broken: open Dependabot PRs not read: repository not found",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	// The newest row comes first.
	if strings.Index(out, "acme/web") > strings.Index(out, "acme/admin") {
		t.Errorf("newest repo not first:\n%s", out)
	}
}

func TestDriftExplainJSONAndList(t *testing.T) {
	cfg := explainFixture(t)
	code, out, _ := run("drift", "-c", cfg, "--package", "react", "--explain", "--json")
	if code != 1 {
		t.Fatalf("code %d\n%s", code, out)
	}
	var doc struct {
		Repos []struct {
			Repo     string `json:"repo"`
			PRsError string `json:"pull_requests_error"`
		} `json:"repos"`
		Packages []struct {
			Name         string `json:"name"`
			Explanations []struct {
				Repo     string   `json:"repo"`
				Versions []string `json:"versions"`
				Kind     string   `json:"kind"`
				PR       *struct {
					Number       int        `json:"number"`
					Target       string     `json:"target"`
					Checks       string     `json:"checks"`
					Failing      []string   `json:"failing"`
					OpenedAt     time.Time  `json:"opened_at"`
					FailingSince *time.Time `json:"failing_since"`
				} `json:"pull_request"`
				Directories []string `json:"directories"`
			} `json:"explanations"`
		} `json:"packages"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(doc.Packages) != 1 || len(doc.Packages[0].Explanations) != 7 {
		t.Fatalf("want 7 explanations of react:\n%s", out)
	}
	kinds := map[string]string{}
	for _, e := range doc.Packages[0].Explanations {
		kinds[e.Repo] = e.Kind
		if e.Repo == "acme/api" {
			if e.PR == nil || e.PR.Number != 142 || e.PR.Target != "19.0.0" || e.PR.Checks != "failing" || e.PR.FailingSince == nil || !e.PR.FailingSince.After(e.PR.OpenedAt) {
				t.Errorf("api PR: %+v", e.PR)
			}
		}
		if e.Repo == "acme/dashboard" && (len(e.Directories) != 1 || e.Directories[0] != "/apps/dashboard") {
			t.Errorf("dashboard directories %v", e.Directories)
		}
	}
	want := map[string]string{"acme/web": "newest", "acme/admin": "ignored", "acme/api": "open-pr", "acme/dashboard": "disabled", "acme/docs": "no-rule", "acme/tools": "unknown", "acme/broken": "unknown"}
	for r, k := range want {
		if kinds[r] != k {
			t.Errorf("%s kind %q, want %q", r, kinds[r], k)
		}
	}
	for _, r := range doc.Repos {
		if (r.PRsError != "") != (r.Repo == "acme/broken") {
			t.Errorf("%s pull_requests_error %q", r.Repo, r.PRsError)
		}
	}

	code, out, stderr := run("drift", "-c", cfg, "--package", "react", "--explain", "--list")
	if code != 1 || !strings.Contains(stderr, "acme/broken: open Dependabot PRs not read") {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
	if !strings.Contains(out, "npm        react    acme/admin") || !strings.Contains(out, "ignored") || strings.Count(out, "\n") != 8 {
		t.Errorf("list:\n%s", out)
	}
}

// Bare --explain lists only the repositories behind, across packages, and
// each repository is read once however many packages it is behind on.
func TestDriftExplainBare(t *testing.T) {
	cfg := explainFixture(t)
	code, out, _ := run("drift", "-c", cfg, "--explain")
	if code != 1 {
		t.Fatalf("code %d\n%s", code, out)
	}
	if rowOf(out, "acme/web") != "" || !strings.Contains(rowOf(out, "acme/admin"), "Major updates ignored") {
		t.Errorf("bare rows:\n%s", out)
	}
	if !strings.Contains(out, "explain one package: "+commandPrefix+" drift --package npm:react --explain -c "+cfg) {
		t.Errorf("missing hint:\n%s", out)
	}
}

// Without --explain nothing but the SBOMs is read.
func TestDriftWithoutExplainReadsNoPRsOrConfig(t *testing.T) {
	useDependencies(t, driftFixture())
	old, oldTrees := newClient, newCoverageClient
	t.Cleanup(func() { newClient, newCoverageClient = old, oldTrees })
	newClient = func() (github.Client, error) { t.Fatal("PRs read without --explain"); return nil, nil }
	newCoverageClient = func() (github.CoverageClient, error) { t.Fatal("tree read without --explain"); return nil, nil }
	cfg := writeConfig(t, "repos:\n  - o/web\n  - o/api\n  - o/cli\n")
	for _, args := range [][]string{{}, {"--package", "react"}, {"--json"}, {"--list"}} {
		if code, out, stderr := run(append([]string{"drift", "-c", cfg}, args...)...); code != 0 || stderr != "" {
			t.Fatalf("%v: code %d, stderr %q\n%s", args, code, stderr, out)
		}
	}
}
