package cmd

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sglavoie/deps-handler/internal/testutil"
	"github.com/sglavoie/deps-handler/pkg/github"
)

// updatePR is a Dependabot PR on branch, failing checks failed, whose one
// commit updates deps, each "name from to kind"; from "-" leaves the
// previous version out.
func updatePR(number int, branch, group string, failed []string, deps ...string) github.PullRequest {
	var b strings.Builder
	b.WriteString("bump\n\n---\nupdated-dependencies:\n")
	for _, d := range deps {
		f := strings.Fields(d)
		fmt.Fprintf(&b, "- dependency-name: %s\n  dependency-version: %s\n", f[0], f[2])
		if f[1] != "-" {
			fmt.Fprintf(&b, "  dependency-previous-version: %s\n", f[1])
		}
		fmt.Fprintf(&b, "  dependency-type: direct:production\n  update-type: version-update:semver-%s\n", f[3])
		if group != "" {
			fmt.Fprintf(&b, "  dependency-group: %s\n", group)
		}
	}
	b.WriteString("...\n\nSigned-off-by: dependabot[bot] <support@github.com>")
	pr := testutil.PR(number)
	pr.HeadRef = branch
	pr.Commits[0].Message = b.String()
	pr.Checks = []github.Check{{Name: "build", State: github.CheckPassed}}
	for _, name := range failed {
		pr.Checks = append(pr.Checks, github.Check{Name: name, State: github.CheckFailed})
	}
	return pr
}

const tsBranch = "dependabot/npm_and_yarn/typescript-5.8.0"

func usePackageFixture(t *testing.T, repos map[string]*github.Repo) {
	fc := &statusClient{fakeClient: &fakeClient{repos: repos}}
	oldClient := newClient
	t.Cleanup(func() {
		newClient = oldClient
		if fc.writes.Load() != 0 {
			t.Errorf("status wrote to GitHub %d times", fc.writes.Load())
		}
	})
	newClient = func() (github.Client, error) { return fc, nil }
}

// The handoff's example: one typescript update failing in two
// repositories, held in a third, mergeable in a fourth.
func TestStatusByPackageExample(t *testing.T) {
	checkout := func(n int) github.PullRequest {
		return updatePR(n, "dependabot/github_actions/actions/checkout-4.2.2", "", nil, "actions/checkout 4.2.1 4.2.2 patch")
	}
	usePackageFixture(t, map[string]*github.Repo{
		"acme/api":    testutil.Repo(updatePR(42, tsBranch, "", []string{"typecheck", "test"}, "typescript 5.7.2 5.8.0 minor"), checkout(43)),
		"acme/web":    testutil.Repo(updatePR(81, tsBranch, "", []string{"typecheck"}, "typescript 5.7.2 5.8.0 minor"), checkout(82)),
		"acme/admin":  testutil.Repo(updatePR(17, tsBranch, "", nil, "typescript 5.7.2 5.8.0 minor")),
		"acme/worker": testutil.Repo(updatePR(23, tsBranch, "", nil, "typescript 5.7.2 5.8.0 minor"), checkout(24)),
	})
	cfg := writeConfig(t, "repos:\n  - acme/api\n  - acme/web\n  - repo: acme/admin\n    max_update_type: patch\n  - acme/worker\n")

	code, out, stderr := run("status", "-c", cfg, "--by-package")
	t.Log("\n" + out)
	if code != 0 || stderr != "" {
		t.Fatalf("by-package = %d, %q\n%s", code, stderr, out)
	}
	for _, want := range []string{
		"PACKAGE           ECOSYSTEM      UPDATE         REPOS  PRS  WOULD MERGE  WAITING  HELD  FAILING",
		"typescript        npm            5.7.2 → 5.8.0  4      4    1            0        1     2 in 2 repos",
		"actions/checkout  githubactions  4.2.1 → 4.2.2  3      3    3            0        0     0",
		"failing in 2 repos: npm:typescript 5.7.2 → 5.8.0",
		"next: " + commandPrefix + " status -c " + cfg + " --package npm:typescript",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}

	code, out, stderr = run("status", "-c", cfg, "--package", "typescript")
	t.Log("\n" + out)
	if code != 0 || stderr != "" {
		t.Fatalf("package = %d, %q\n%s", code, stderr, out)
	}
	for _, want := range []string{
		"typescript (npm)  5.7.2 → 5.8.0  ·  4 PRs in 4 repos",
		"  acme/api#42     failing      typecheck, test\n",
		"  acme/web#81     failing      typecheck\n",
		"  acme/admin#17   held         minor",
		"  acme/worker#23  would merge\n",
		"  shared failing check in 2 repos: typecheck\n",
		"diagnose one: " + commandPrefix + " pr diagnose acme/api#42 -c " + cfg,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(out, "checkout") || strings.Contains(out, "in 2 repos: test") {
		t.Error("drill-down shows another package or an unshared check")
	}
}

// The cases most likely to mislead: several PRs in one repo, different
// starting versions, grouped updates listing a package twice, missing
// metadata, an unknown ecosystem and a repository that cannot be read.
func TestStatusByPackageMisleadingCases(t *testing.T) {
	grouped := updatePR(7, "dependabot/npm_and_yarn/lint-group", "lint", []string{"lint"},
		"typescript 5.7.2 5.8.0 minor", "eslint 9.1.0 9.2.0 minor")
	// A second commit listing typescript again must not count the PR twice.
	grouped.Commits = append(grouped.Commits, grouped.Commits[0])
	grouped.CommitCount = 2
	humanFix := updatePR(9, tsBranch, "", nil, "typescript 5.7.2 5.8.0 minor")
	humanFix.Commits = append(humanFix.Commits, github.Commit{OID: "fix", Message: "fix types"})
	humanFix.CommitCount = 2
	noMetadata := testutil.PR(11)
	noMetadata.Title = "Bump typescript from 5.7.2 to 5.8.0"
	noMetadata.Commits[0].Message = "Bump typescript from 5.7.2 to 5.8.0"
	usePackageFixture(t, map[string]*github.Repo{
		"acme/mono": testutil.Repo(
			updatePR(1, "dependabot/npm_and_yarn/apps/a/typescript-5.8.0", "", []string{"typecheck"}, "typescript 5.7.2 5.8.0 minor"),
			updatePR(2, "dependabot/npm_and_yarn/apps/b/typescript-5.8.0", "", []string{"typecheck"}, "typescript 5.7.2 5.8.0 minor"),
			updatePR(3, "dependabot/npm_and_yarn/apps/c/typescript-5.8.0", "", []string{"typecheck"}, "typescript 5.7.2 5.8.0 minor"),
		),
		"acme/legacy":     testutil.Repo(updatePR(5, tsBranch, "", []string{"typecheck"}, "typescript 5.6.3 5.8.0 minor"), grouped, humanFix, noMetadata),
		"acme/odd":        testutil.Repo(updatePR(8, "dependabot-npm_and_yarn-typescript-5.8.0", "", nil, "typescript - 5.8.0 minor")),
		"other/elsewhere": testutil.Repo(updatePR(4, tsBranch, "", []string{"typecheck"}, "typescript 5.7.2 5.8.0 minor")),
	})
	cfg := writeConfig(t, "repos:\n  - acme/mono\n  - acme/legacy\n  - acme/odd\n  - acme/missing\n  - other/elsewhere\n")

	code, out, _ := run("status", "-c", cfg, "--owner", "acme", "--by-package")
	t.Log("\n" + out)
	out = squash(out)
	if code != 1 {
		t.Errorf("a failed read must exit 1, got %d", code)
	}
	for _, want := range []string{
		// Three failures in one monorepo are one repository; the human
		// commit keeps #9 in its group, the duplicate keeps #7 counted once.
		"typescript npm 5.7.2 → 5.8.0 2 5 0 0 1 4 in 2 repos",
		"typescript npm 5.6.3 → 5.8.0 1 1 0 0 0 1 in 1 repo",
		"eslint npm 9.1.0 → 9.2.0 1 1 0 0 0 1 in 1 repo",
		"typescript ? ? → 5.8.0 1 1 1 0 0 0",
		"failing in 2 repos: npm:typescript 5.7.2 → 5.8.0",
		"ecosystem ?: ",
		"version ?: ",
		"not grouped: acme/legacy#11 has no dependency metadata",
		"acme/missing: error: ",
		"1 repo failed; their PRs are not counted",
		"--owner acme --package npm:typescript",
	} {
		if !strings.Contains(out, squash(want)) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(out, "elsewhere") || strings.Contains(out, "failing in 2 repos: npm:typescript 5.6.3") {
		t.Error("owner filter not applied or transitions merged")
	}

	code, out, _ = run("status", "-c", cfg, "--owner", "acme", "--package", "npm:typescript")
	t.Log("\n" + out)
	out = squash(out)
	if code != 1 {
		t.Errorf("a failed read must exit 1, got %d", code)
	}
	for _, want := range []string{
		"typescript (npm)  5.7.2 → 5.8.0  ·  5 PRs in 2 repos",
		"typescript (npm)  5.6.3 → 5.8.0  ·  1 PR in 1 repo",
		"acme/legacy#7 failing lint · shared with 1 other update in group lint",
		"acme/legacy#9 held commit fix has no author; left for a human · a commit has no dependency metadata",
		"not grouped: acme/legacy#11 has no dependency metadata (held): Bump typescript from 5.7.2 to 5.8.0",
		"acme/missing: error: ",
	} {
		if !strings.Contains(out, squash(want)) {
			t.Errorf("missing %q", want)
		}
	}
	// Typecheck fails in two repositories, but from different starting
	// versions: no shared check within one transition. The
	// ecosystem-qualified name leaves the unknown ecosystem out.
	if strings.Contains(out, "shared failing check") || strings.Contains(out, "elsewhere") || strings.Contains(out, "acme/odd") || strings.Contains(out, "ecosystem ?") {
		t.Error("transitions merged, owner filter or ecosystem selector not applied")
	}
	if _, out, _ = run("status", "-c", cfg, "--owner", "acme", "--package", "typescript"); !strings.Contains(out, "typescript (?)  ? → 5.8.0  ·  1 PR in 1 repo\n  acme/odd#8  would merge\n") {
		t.Errorf("bare name misses the unknown ecosystem:\n%s", out)
	}
}

func TestStatusPackageFlags(t *testing.T) {
	_, cfg := runFixture(t)
	for _, args := range [][]string{
		{"--by-package", "--json"}, {"--package", "x", "--format", "json"}, {"--package", ""}, {"--package", "npm:"},
		{"--by-package", "--package", "x"}, {"--package", "x", "--apply"},
	} {
		if code, _, stderr := run(append([]string{"status", "-c", cfg}, args...)...); code != 2 {
			t.Errorf("%v: code %d, %s", args, code, stderr)
		}
	}
	if code, _, stderr := run("dependabot", "-c", cfg, "--by-package"); code != 2 {
		t.Errorf("dependabot accepts --by-package: %d, %s", code, stderr)
	}
	if code, out, _ := run("status", "-c", cfg, "--package", "nothing-like-it", "--list"); code != 0 || !strings.Contains(out, "no open Dependabot PRs update nothing-like-it") {
		t.Errorf("unmatched package = %d:\n%s", code, out)
	}
}

// squash collapses the column padding of out, for checks that do not depend
// on the other rows' widths.
func squash(out string) string { return strings.Join(strings.Fields(out), " ") }
