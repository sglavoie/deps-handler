package cmd

import (
	"slices"
	"strings"
	"testing"

	"github.com/sglavoie/deps-handler/internal/testutil"
	"github.com/sglavoie/deps-handler/pkg/github"
)

// The plan's acceptance example: typescript 5.8.0 eligible in two
// repositories from different versions, beside a react update in one,
// grouped with eslint in a third and at 5.8.1 in a fourth.
func TestDependabotPackageTargetsOneRelease(t *testing.T) {
	react := updatePR(44, "dependabot/npm_and_yarn/react-19.1.0", "", nil, "react 19.0.0 19.1.0 minor")
	behind := updatePR(45, "dependabot/npm_and_yarn/lodash-4.17.22", "", nil, "lodash 4.17.21 4.17.22 patch")
	behind.MergeState = "BEHIND"
	// Named like the release, but without metadata to tell its updates.
	unread := testutil.PR(46)
	unread.HeadRef = tsBranch
	fc := &fakeClient{repos: map[string]*github.Repo{
		"acme/api":    testutil.Repo(updatePR(42, tsBranch, "", nil, "typescript 5.7.2 5.8.0 minor"), react, behind, unread),
		"acme/web":    testutil.Repo(updatePR(81, tsBranch, "", nil, "TypeScript 5.6.3 5.8.0 minor")),
		"acme/admin":  testutil.Repo(updatePR(17, "dependabot/npm_and_yarn/dev-a1b2c3", "dev", nil, "eslint 9.1.0 9.2.0 minor", "typescript 5.7.2 5.8.0 minor")),
		"acme/worker": testutil.Repo(updatePR(23, "dependabot/npm_and_yarn/typescript-5.8.1", "", nil, "typescript 5.7.2 5.8.1 minor")),
		// Failing, so the applied run has a finding to follow up.
		"acme/docs": testutil.Repo(updatePR(9, tsBranch, "", []string{"typecheck"}, "typescript 5.7.2 5.8.0 minor")),
	}}
	useClient(t, fc)
	cfg := writeConfig(t, "repos:\n  - acme/api\n  - acme/web\n  - acme/admin\n  - acme/worker\n  - acme/docs\n")
	useHoldClock(t, testutil.T0)

	code, out, stderr := run("dependabot", "-c", cfg, "--package", "node:typescript@5.8.0", "--list")
	t.Log("\n" + out)
	if code != 0 || len(fc.merges) != 0 {
		t.Fatalf("dry run: %d %q, merges %v", code, stderr, fc.merges)
	}
	for _, want := range []string{"5 repos: 2 would merge, 1 skipped", "no open Dependabot PRs update only npm:typescript@5.8.0", "only PRs updating every dependency to npm:typescript@5.8.0", "--apply acts on these alone", "rerun with --apply to merge"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run: missing %q", want)
		}
	}
	for _, unwanted := range []string{"#44", "#45", "#46", "#17", "#23", "rebase"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("dry run shows %q", unwanted)
		}
	}

	// --parallel 1: acme/api is read again after its merge, and the react
	// and lodash PRs are still out of scope.
	code, out, stderr = run("dependabot", "-c", cfg, "--package", "npm:typescript@5.8.0", "--apply", "--parallel", "1", "--owner", "acme")
	if code != 0 || !slices.Equal(fc.merges, []int{42, 81}) {
		t.Fatalf("apply: %d %q, merges %v\n%s", code, stderr, fc.merges, out)
	}
	if want := " dependabot -c " + shellQuote(cfg) + " --owner acme --package npm:typescript@5.8.0 --open\n"; !strings.Contains(out, want) {
		t.Errorf("follow-up lacks the selector: want %q in\n%s", want, out)
	}

	// Held, the same release is kept back everywhere.
	fc.merges = nil
	fc.repos["acme/api"].PullRequests[0].Number = 142
	fc.repos["acme/web"].PullRequests[0].Number = 181
	if code, _, stderr := run("hold", "npm:typescript@5.8.0", "--for", "7d", "--reason", "Breaks typechecking"); code != 0 {
		t.Fatal(stderr)
	}
	code, out, _ = run("dependabot", "-c", cfg, "--package", "npm:typescript@5.8.0", "--apply", "--list")
	if code != 0 || len(fc.merges) != 0 || strings.Count(out, "on hold: npm:typescript@5.8.0") != 2 {
		t.Fatalf("held: %d, merges %v\n%s", code, fc.merges, out)
	}
}

func TestDependabotPackageRejectsBadSelectors(t *testing.T) {
	_, cfg := runFixture(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--package", "npm:typescript"}, "want ecosystem:name@version"},
		{[]string{"--package", "typescript@5.8.0"}, "want ecosystem:name@version"},
		{[]string{"--package", "npm:typescript@"}, "want ecosystem:name@version"},
		{[]string{"--package", ""}, "want ecosystem:name@version"},
		{[]string{"-p", "npm:a@1", "-p", "npm:b@2"}, "one release per run"},
	} {
		if code, _, stderr := run(append([]string{"dependabot", "-c", cfg}, c.args...)...); code != 2 || !strings.Contains(stderr, c.want) {
			t.Errorf("%v: %d %q; want 2 with %q", c.args, code, stderr, c.want)
		}
	}
}
