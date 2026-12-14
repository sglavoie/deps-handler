package coverage

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const rootNPM = "version: 2\nupdates:\n  - package-ecosystem: npm\n    directory: /\n    schedule:\n      interval: weekly\n"

// rows renders projects as "eco dir coverage" lines for comparison.
func rows(r Result) []string {
	var out []string
	for _, p := range r.Projects {
		out = append(out, fmt.Sprintf("%s %s %s", p.Ecosystem, p.Directory, p.Coverage))
	}
	return out
}

func audit(t *testing.T, s Snapshot) Result {
	t.Helper()
	if s.Files == nil {
		s.Files = map[string][]byte{}
	}
	for _, p := range WorkspaceFiles(s.Paths) {
		if _, ok := s.Files[p]; !ok {
			t.Fatalf("test reads %s but gives no text", p)
		}
	}
	if s.ConfigPath == "" && s.Config != nil {
		s.ConfigPath = ".github/dependabot.yml"
	}
	s.Branch = "main"
	r, err := Audit(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func want(t *testing.T, r Result, lines ...string) {
	t.Helper()
	if got := rows(r); !slices.Equal(got, lines) {
		t.Errorf("projects:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(lines, "\n"))
	}
}

// The handoff example: an independent app under /apps/admin and workflows
// beside a root npm project, of which only the root is configured.
func TestIndependentAppIsMissing(t *testing.T) {
	r := audit(t, Snapshot{
		Paths:  []string{".github/dependabot.yml", ".github/workflows/ci.yml", "apps/admin/package.json", "package.json", "package-lock.json"},
		Files:  map[string][]byte{"package.json": []byte(`{"name":"storefront"}`)},
		Config: []byte(rootNPM),
	})
	want(t, r, "npm / covered", "npm /apps/admin missing", "github-actions / missing")
	if r.Suggestion == nil || !r.Suggestion.Append || r.Suggestion.Path != ".github/dependabot.yml" {
		t.Fatalf("suggestion %+v", r.Suggestion)
	}
	wantYAML := "  - package-ecosystem: npm\n    directory: /apps/admin\n    schedule:\n      interval: weekly\n" +
		"  - package-ecosystem: github-actions\n    directory: /\n    schedule:\n      interval: weekly\n"
	if r.Suggestion.YAML != wantYAML {
		t.Errorf("yaml:\n%s\nwant:\n%s", r.Suggestion.YAML, wantYAML)
	}
}

// The same tree, but the root's workspaces claim the app: the root's rule
// carries it, so it is no gap.
func TestWorkspaceMemberFoldsIntoRoot(t *testing.T) {
	for name, files := range map[string]map[string][]byte{
		"npm":       {"package.json": []byte(`{"workspaces":["apps/*"]}`)},
		"yarn":      {"package.json": []byte(`{"workspaces":{"packages":["apps/**"]}}`)},
		"pnpm":      {"package.json": []byte(`{}`), "pnpm-workspace.yaml": []byte("packages:\n  - 'apps/*'\n")},
		"dot-slash": {"package.json": []byte(`{"workspaces":["./apps/admin"]}`)},
	} {
		t.Run(name, func(t *testing.T) {
			paths := []string{"apps/admin/package.json", "package.json"}
			if _, ok := files["pnpm-workspace.yaml"]; ok {
				paths = append(paths, "pnpm-workspace.yaml")
			}
			r := audit(t, Snapshot{Paths: paths, Files: files, Config: []byte(rootNPM)})
			want(t, r, "npm / covered")
			if !slices.Equal(r.Projects[0].Members, []string{"/apps/admin"}) || r.Suggestion != nil {
				t.Errorf("members %v, suggestion %+v", r.Projects[0].Members, r.Suggestion)
			}
		})
	}
	// A negated pattern leaves the app out of the workspace.
	r := audit(t, Snapshot{
		Paths:  []string{"apps/admin/package.json", "package.json", "pnpm-workspace.yaml"},
		Files:  map[string][]byte{"package.json": []byte(`{}`), "pnpm-workspace.yaml": []byte("packages: ['apps/*', '!apps/admin']\n")},
		Config: []byte(rootNPM),
	})
	want(t, r, "npm / covered", "npm /apps/admin missing")
}

func TestUnreadableWorkspaceIsUncertain(t *testing.T) {
	r := audit(t, Snapshot{
		Paths:  []string{"apps/admin/package.json", "package.json"},
		Files:  map[string][]byte{"package.json": []byte(`{"workspaces": [`)},
		Config: []byte(rootNPM),
	})
	want(t, r, "npm / covered", "npm /apps/admin uncertain")
	if r.Suggestion != nil || !strings.Contains(r.Projects[1].Reason, "workspace member of /") {
		t.Errorf("%+v %+v", r.Projects[1], r.Suggestion)
	}
}

func TestDirectoriesPatterns(t *testing.T) {
	config := `version: 2
updates:
  - package-ecosystem: gomod
    directories: ["/", "/services/*"]
    schedule: {interval: weekly}
  - package-ecosystem: docker
    directories: ["/**"]
    schedule: {interval: weekly}
  - package-ecosystem: github-actions
    directory: /.github/workflows
    schedule: {interval: weekly}
  - package-ecosystem: npm
    directory: /web/*
    schedule: {interval: weekly}
`
	r := audit(t, Snapshot{
		Paths: []string{
			".github/workflows/ci.yaml", ".github/actions/setup/action.yml",
			"Dockerfile", "deploy/api.Dockerfile", "deploy/.dockerignore",
			"go.mod", "services/api/go.mod", "services/api/tools/go.mod",
			"internal/x/testdata/go.mod", "vendor/m/go.mod",
			"web/app/package.json", "web/app/node_modules/x/package.json",
		},
		Config: []byte(config),
	})
	want(t, r,
		"docker / covered", "docker /deploy covered",
		"gomod / covered", "gomod /services/api covered", "gomod /services/api/tools missing",
		"npm /web/app missing", // directory takes no patterns
		"github-actions / covered", "github-actions /.github/actions/setup missing",
	)
}

func TestNoConfigSuggestsStarter(t *testing.T) {
	r := audit(t, Snapshot{Paths: []string{".github/workflows/ci.yml", "go.mod"}})
	want(t, r, "gomod / missing", "github-actions / missing")
	if r.Suggestion == nil || r.Suggestion.Append || r.Suggestion.Path != ".github/dependabot.yml" ||
		!strings.HasPrefix(r.Suggestion.YAML, "version: 2\nupdates:\n  - package-ecosystem: gomod\n") {
		t.Fatalf("suggestion %+v", r.Suggestion)
	}
}

func TestDisabledAndOtherBranch(t *testing.T) {
	r := audit(t, Snapshot{
		Paths: []string{"go.mod", "Dockerfile", "bun.lock", "package.json"},
		Config: []byte(`version: 2
updates:
  - {package-ecosystem: gomod, directory: /, open-pull-requests-limit: 0}
  - {package-ecosystem: docker, directory: /, target-branch: develop}
  - {package-ecosystem: docker, directory: /, target-branch: main}
`),
	})
	want(t, r, "bun / missing", "docker / covered", "gomod / disabled")
	r = audit(t, Snapshot{Paths: []string{"Dockerfile"}, Config: []byte("version: 2\nupdates:\n  - {package-ecosystem: docker, directory: /, target-branch: develop}\n")})
	want(t, r, "docker / uncertain")
	if r.Suggestion != nil {
		t.Errorf("suggested %+v", r.Suggestion)
	}
}

func TestBadConfigIsAnError(t *testing.T) {
	for config, msg := range map[string]string{
		"updates: [": "cannot parse",
		"version: 1": "version must be 2",
		"version: 2\nupdates:\n  - {package-ecosystem: npm}": "no directory",
	} {
		_, err := Audit(Snapshot{ConfigPath: ".github/dependabot.yml", Config: []byte(config)})
		if err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: %v", config, err)
		}
	}
}

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, dir string
		want         bool
	}{
		{"/", "/", true}, {"/*", "/a", true}, {"/*", "/", false}, {"/*", "/a/b", false},
		{"/**", "/", true}, {"/**", "/a/b", true}, {"/a/**/c", "/a/c", true}, {"/a/**/c", "/a/x/y/c", true},
		{"apps/lib-*", "/apps/lib-x", true}, {"/apps/", "/apps", true},
	} {
		if got := match(c.pattern, c.dir); got != c.want {
			t.Errorf("match(%q, %q) = %v", c.pattern, c.dir, got)
		}
	}
}
