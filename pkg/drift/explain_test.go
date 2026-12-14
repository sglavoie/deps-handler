package drift

import (
	"errors"
	"strings"
	"testing"

	"github.com/sglavoie/deps-handler/pkg/coverage"
)

// evidence audits files, a path to its text, as a repository's default
// branch; a text of "!" cannot be read.
func evidence(t *testing.T, files map[string]string) *Evidence {
	t.Helper()
	s := coverage.Snapshot{Branch: "main", Files: map[string][]byte{}}
	for p, text := range files {
		s.Paths = append(s.Paths, p)
		if text != "!" {
			s.Files[p] = []byte(text)
		}
	}
	if text, ok := files[".github/dependabot.yml"]; ok {
		s.ConfigPath, s.Config = ".github/dependabot.yml", []byte(text)
	}
	res, err := coverage.Audit(s)
	if err != nil {
		t.Fatal(err)
	}
	return &Evidence{Coverage: &res, ConfigPath: s.ConfigPath, Read: func(p string) ([]byte, error) {
		if files[p] == "!" {
			return nil, errors.New("boom")
		}
		return s.Files[p], nil
	}}
}

func reactDrift(eco string, versions ...string) Package {
	p := Package{Ecosystem: eco, Name: "react", Level: Major, Newest: versions[0]}
	for i, v := range versions {
		p.Versions = append(p.Versions, Version{Version: v, Repos: []string{[]string{"new", "old", "other"}[i]}})
	}
	return p
}

const twoApps = "version: 2\nupdates:\n  - package-ecosystem: npm\n    directory: /apps/web\n"

func TestExplainProjectOwnership(t *testing.T) {
	react := reactDrift("npm", "19.0.0", "18.3.1")
	for _, tc := range []struct {
		name  string
		files map[string]string
		kind  Kind
		want  string
	}{
		{"the manifest names the covered app, not the uncovered one", map[string]string{
			".github/dependabot.yml": twoApps,
			"apps/web/package.json":  `{"dependencies": {"react": "^18"}}`,
			"apps/cli/package.json":  `{"dependencies": {"commander": "^12"}}`,
		}, KindUnknown, "Unknown — covered by updates[0] for /apps/web, no matching open PR"},
		{"no manifest names it", map[string]string{
			".github/dependabot.yml": twoApps,
			"apps/web/package.json":  `{}`,
			"apps/cli/package.json":  `{}`,
		}, KindUnknown, "react could be in /apps/cli (missing) or /apps/web (covered); no manifest names it"},
		{"a manifest cannot be read", map[string]string{
			".github/dependabot.yml": twoApps,
			"apps/web/package.json":  "!",
			"apps/cli/package.json":  `{}`,
		}, KindUnknown, "could not read apps/web/package.json"},
		{"every candidate says the same", map[string]string{
			".github/dependabot.yml": "version: 2\nupdates: []\n",
			"apps/web/package.json":  `{}`,
			"apps/cli/package.json":  `{}`,
		}, KindNoRule, "No matching Dependabot rule for /apps/cli; No matching Dependabot rule for /apps/web"},
		{"used in both, for different reasons", map[string]string{
			".github/dependabot.yml": twoApps,
			"apps/web/package.json":  `{"dependencies": {"react": "^18"}}`,
			"apps/cli/package.json":  `{"devDependencies": {"react": "^18"}}`,
		}, KindMixed, "No matching Dependabot rule for /apps/cli; covered by updates[0] for /apps/web"},
		{"a workspace member's manifest counts for its root", map[string]string{
			".github/dependabot.yml":   "version: 2\nupdates:\n  - package-ecosystem: npm\n    directory: /\n    allow:\n      - dependency-name: lodash\n",
			"package.json":             `{"workspaces": ["packages/*"]}`,
			"packages/ui/package.json": `{"peerDependencies": {"react": "*"}}`,
			"docs/package.json":        `{}`,
		}, KindNotAllowed, "react is not in the allow list of updates[0]"},
		{"no config", map[string]string{"package.json": `{}`}, KindNoConfig, "No Dependabot config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := Explain(react, "old", evidence(t, tc.files))
			if e.Kind != tc.kind || !strings.Contains(e.Reason, tc.want) {
				t.Errorf("got %s %q, want %s %q", e.Kind, e.Reason, tc.kind, tc.want)
			}
		})
	}
}

func TestExplainIgnoreRules(t *testing.T) {
	config := func(ignore string) map[string]string {
		return map[string]string{
			".github/dependabot.yml": "version: 2\nupdates:\n  - package-ecosystem: npm\n    directory: /\n    ignore:\n" + ignore,
			"package.json":           `{}`,
		}
	}
	react := reactDrift("npm", "19.1.0", "19.0.2")
	for _, tc := range []struct{ ignore, want string }{
		{"      - dependency-name: react\n", "All updates ignored for react"},
		{"      - dependency-name: \"reac*\"\n        update-types: [version-update:semver-minor]\n", "Minor updates ignored for reac*"},
		{"      - dependency-name: react\n        update-types: [version-update:semver-major]\n", "Unknown — covered by updates[0] for /"},
		{"      - dependency-name: react\n        versions: \">= 19.1, < 20\"\n", "Versions >= 19.1, < 20 ignored for react"},
		{"      - dependency-name: react\n        versions: [\"18.x\", \"19.x\"]\n", "Versions 19.x ignored for react"},
		{"      - dependency-name: react\n        versions: [\"20.x\"]\n", "Unknown — covered"},
		{"      - dependency-name: react\n        versions: [\"^19.0.0\"]\n", "an ignore rule for react (versions ^19.0.0)"},
		{"      - dependency-name: vue\n", "Unknown — covered"},
	} {
		if e := Explain(react, "old", evidence(t, config(tc.ignore))); !strings.Contains(e.Reason, tc.want) {
			t.Errorf("%q: got %q, want %q", tc.ignore, e.Reason, tc.want)
		}
	}
}

func TestExplainPartialAndUnordered(t *testing.T) {
	react := reactDrift("npm", "19.0.0", "18.3.1")
	if e := Explain(react, "old", &Evidence{PRsErr: errors.New("x"), ConfigErr: errors.New("y")}); e.Reason != "Unknown — Dependabot config could not be read, open PRs could not be read" {
		t.Errorf("both failed: %q", e.Reason)
	}
	// A missing rule settles it even when the PRs could not be read.
	ev := evidence(t, map[string]string{".github/dependabot.yml": "version: 2\nupdates: []\n", "package.json": "{}"})
	ev.PRsErr = errors.New("x")
	if e := Explain(react, "old", ev); e.Kind != KindNoRule {
		t.Errorf("no rule: %s %q", e.Kind, e.Reason)
	}
	ev = evidence(t, map[string]string{".github/dependabot.yml": "version: 2\nupdates:\n  - package-ecosystem: npm\n    directory: /\n", "package.json": "{}"})
	ev.PRsUnread = 3
	if e := Explain(react, "old", ev); !strings.Contains(e.Reason, "no matching PR among the 0 open PRs read (3 more unread)") {
		t.Errorf("unread PRs: %q", e.Reason)
	}

	pinned := Package{Ecosystem: "githubactions", Name: "actions/checkout", Level: Unordered, Versions: []Version{
		{Version: "11bd71901bbe5b1630ceea73d27597364c9af683", Repos: []string{"a"}},
		{Version: "b4ffde65f46336ab88eb53be808477a3936bae11", Repos: []string{"b"}},
	}}
	ev = evidence(t, map[string]string{".github/dependabot.yml": "version: 2\nupdates:\n  - package-ecosystem: github-actions\n    directory: /\n", ".github/workflows/ci.yml": ""})
	if e := Explain(pinned, "a", ev); e.Kind != KindUnknown || !strings.Contains(e.Reason, "versions cannot be ordered, so none is newest") {
		t.Errorf("unordered: %s %q", e.Kind, e.Reason)
	}

	// Ecosystems coverage cannot locate are settled only by a config
	// without any rule for them.
	django := Package{Ecosystem: "pypi", Name: "django", Level: Major, Newest: "5.0", Versions: []Version{{"5.0", []string{"a"}}, {"4.2", []string{"b"}}}}
	if e := Explain(django, "b", ev); e.Kind != KindNoRule || e.Reason != "No Dependabot rule for pip or uv or pipenv or poetry in .github/dependabot.yml" {
		t.Errorf("pypi: %s %q", e.Kind, e.Reason)
	}
}

func TestInRange(t *testing.T) {
	for _, tc := range []struct {
		expr, v string
		in, ok  bool
	}{
		{">=19", "19.0.0", true, true},
		{">= 19.0.0, < 20", "20.0.0", false, true},
		{"19.x", "19.4.1", true, true},
		{"19.*", "18.4.1", false, true},
		{"19", "19.4.1", true, true},
		{"19.0.0", "19.0.1", false, true},
		{"< 18 || >= 19", "19.1.0", true, true},
		{"*", "1.0.0", true, true},
		{"~> 19.0", "19.1.0", false, false},
		{"[1.0,2.0)", "1.5", false, false},
	} {
		if in, ok := inRange("npm", tc.expr, tc.v); in != tc.in || ok != tc.ok {
			t.Errorf("inRange(%q, %q) = %v, %v; want %v, %v", tc.expr, tc.v, in, ok, tc.in, tc.ok)
		}
	}
}
