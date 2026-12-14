package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sglavoie/deps-handler/internal/testutil"
	"github.com/sglavoie/deps-handler/pkg/github"
)

// useHoldClock gives the hold commands the fixtures' clock and a fresh
// state directory.
func useHoldClock(t *testing.T, at time.Time) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	old := holdClock
	holdClock = func() time.Time { return at }
	t.Cleanup(func() { holdClock = old })
}

func TestHoldCommands(t *testing.T) {
	useHoldClock(t, testutil.T0)
	if code, out, _ := run("holds"); code != 0 || out != "no active holds\n" {
		t.Fatalf("empty: %d %q", code, out)
	}
	until := testutil.T0.Add(7 * 24 * time.Hour).Local().Format("2006-01-02 15:04")
	code, out, stderr := run("hold", "npm:typescript@5.8.0", "--for", "7d", "--reason", "Breaks typechecking")
	if code != 0 || out != "held npm:typescript@5.8.0 until "+until+": Breaks typechecking\n" {
		t.Fatalf("hold: %d %q %q", code, out, stderr)
	}
	if code, out, _ := run("hold", "node:@types/node@22.0.0", "--for", "36h", "--reason", "upstream bug"); code != 0 || !strings.Contains(out, "held npm:@types/node@22.0.0 ") {
		t.Fatalf("scoped: %d %q", code, out)
	}
	// Holding it again replaces its reason and expiry.
	until = testutil.T0.Add(2 * 24 * time.Hour).Local().Format("2006-01-02 15:04")
	if code, out, _ := run("hold", "NPM:TypeScript@5.8.0", "--for", "2d", "--reason", "Still broken"); code != 0 || !strings.HasPrefix(out, "updated hold on npm:TypeScript@5.8.0 until "+until) {
		t.Fatalf("update: %d %q", code, out)
	}
	code, out, _ = run("holds")
	if code != 0 || strings.Count(out, "\n") != 3 || !strings.Contains(squash(out), "npm:TypeScript@5.8.0 "+until+" Still broken") {
		t.Fatalf("holds: %d\n%s", code, out)
	}
	code, out, _ = run("holds", "--json")
	var doc struct {
		Holds []struct{ Ecosystem, Name, Version, Reason string }
	}
	if err := json.Unmarshal([]byte(out), &doc); code != 0 || err != nil || len(doc.Holds) != 2 || doc.Holds[1].Name != "@types/node" || doc.Holds[1].Version != "22.0.0" {
		t.Fatalf("json: %d %v\n%s", code, err, out)
	}

	if code, out, _ := run("unhold", "npm:typescript@5.8.0"); code != 0 || out != "lifted hold on npm:typescript@5.8.0\n" {
		t.Fatalf("unhold: %d %q", code, out)
	}
	if code, _, stderr := run("unhold", "npm:typescript@5.8.0"); code != 1 || !strings.Contains(stderr, "no active hold on npm:typescript@5.8.0") {
		t.Fatalf("unhold again: %d %q", code, stderr)
	}
	// Expired holds are not listed and cannot be lifted.
	holdClock = func() time.Time { return testutil.T0.Add(36 * time.Hour) }
	if code, out, _ := run("holds"); code != 0 || out != "no active holds\n" {
		t.Fatalf("after expiry: %d %q", code, out)
	}
}

func TestHoldRejectsBadInput(t *testing.T) {
	useHoldClock(t, testutil.T0)
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no ecosystem":  {[]string{"hold", "typescript@5.8.0", "--for", "7d", "--reason", "x"}, "want ecosystem:name@version"},
		"no version":    {[]string{"hold", "npm:@types/node", "--for", "7d", "--reason", "x"}, "want ecosystem:name@version"},
		"empty version": {[]string{"hold", "npm:typescript@", "--for", "7d", "--reason", "x"}, "want ecosystem:name@version"},
		"no duration":   {[]string{"hold", "npm:typescript@5.8.0", "--reason", "x"}, "--for needs a duration"},
		"zero days":     {[]string{"hold", "npm:typescript@5.8.0", "--for", "0d", "--reason", "x"}, "not a positive duration"},
		"negative":      {[]string{"hold", "npm:typescript@5.8.0", "--for", "-2h", "--reason", "x"}, "not a positive duration"},
		"garbage":       {[]string{"hold", "npm:typescript@5.8.0", "--for", "a week", "--reason", "x"}, "not a positive duration"},
		"week unit":     {[]string{"hold", "npm:typescript@5.8.0", "--for", "1w", "--reason", "x"}, "not a positive duration"},
		"no reason":     {[]string{"hold", "npm:typescript@5.8.0", "--for", "7d", "--reason", " "}, "--reason needs a reason"},
		"unhold bad":    {[]string{"unhold", "typescript"}, "want ecosystem:name@version"},
		"unhold none":   {[]string{"unhold"}, "requires at least 1 arg"},
	} {
		if code, _, stderr := run(c.args...); code != 2 || !strings.Contains(stderr, c.want) {
			t.Errorf("%s: %d %q; want 2 with %q", name, code, stderr, c.want)
		}
	}
	if code, out, _ := run("holds"); code != 0 || out != "no active holds\n" {
		t.Errorf("a rejected hold was kept: %q", out)
	}
}

// The handoff's workflow: typescript 5.8.0 fails in one repository and
// would merge elsewhere, from different versions and in a group. Holding
// it keeps all of those back while the unrelated updates and 5.8.1 merge.
func TestHoldWorkflow(t *testing.T) {
	checkout := func(n int) github.PullRequest {
		return updatePR(n, "dependabot/github_actions/actions/checkout-4.2.2", "", nil, "actions/checkout 4.2.1 4.2.2 patch")
	}
	fc := &fakeClient{repos: map[string]*github.Repo{
		"acme/api":    testutil.Repo(updatePR(42, tsBranch, "", []string{"typecheck"}, "typescript 5.7.2 5.8.0 minor"), checkout(43)),
		"acme/web":    testutil.Repo(updatePR(81, tsBranch, "", nil, "typescript 5.6.3 5.8.0 minor"), checkout(82)),
		"acme/admin":  testutil.Repo(updatePR(17, "dependabot/npm_and_yarn/dev-a1b2c3", "dev", nil, "eslint 9.1.0 9.2.0 minor", "typescript 5.7.2 5.8.0 minor")),
		"acme/worker": testutil.Repo(updatePR(23, "dependabot/npm_and_yarn/typescript-5.8.1", "", nil, "typescript 5.7.2 5.8.1 minor")),
	}}
	useClient(t, fc)
	cfg := writeConfig(t, "repos:\n  - acme/api\n  - acme/web\n  - acme/admin\n  - acme/worker\n")
	useHoldClock(t, testutil.T0)
	if code, out, stderr := run("hold", "npm:typescript@5.8.0", "--for", "7d", "--reason", "Breaks typechecking"); code != 0 {
		t.Fatalf("hold: %d %q %q", code, out, stderr)
	}
	until := testutil.T0.Add(7 * 24 * time.Hour).Local().Format("2006-01-02 15:04")
	reason := "on hold: npm:typescript@5.8.0 until " + until + " (Breaks typechecking)"

	code, out, _ := run("status", "-c", cfg)
	t.Log("\n" + out)
	for _, want := range []string{
		"acme/web: 1 would merge / 0 waiting / 1 held / 0 failing",
		"acme/admin: 0 would merge / 0 waiting / 1 held / 0 failing",
		reason + ": acme/web#81, acme/admin#17",
	} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("status: missing %q", want)
		}
	}
	code, out, _ = run("status", "-c", cfg, "--package", "npm:typescript")
	t.Log("\n" + out)
	for _, want := range []string{
		"acme/api#42 failing typecheck",
		"typescript (npm) 5.6.3 → 5.8.0 · 1 PR in 1 repo acme/web#81 held " + reason,
		"acme/admin#17 held " + reason + " · shared with 1 other update in group dev",
		"typescript (npm) 5.7.2 → 5.8.1 · 1 PR in 1 repo acme/worker#23 would merge",
	} {
		if code != 0 || !strings.Contains(squash(out), want) {
			t.Errorf("status --package: missing %q", want)
		}
	}
	code, out, _ = run("status", "-c", cfg, "--by-package")
	if code != 0 || !strings.Contains(squash(out), "typescript npm 5.7.2 → 5.8.0 2 2 0 0 1 1 in 1 repo") || !strings.Contains(out, reason) {
		t.Errorf("by-package:\n%s", out)
	}
	code, out, _ = run("status", "-c", cfg, "--json")
	if code != 0 || !strings.Contains(out, `"hold": {`) || !strings.Contains(out, `"reason": "Breaks typechecking"`) {
		t.Errorf("json has no hold:\n%s", out)
	}
	// The dry run agrees with apply.
	if code, out, _ := run("dependabot", "-c", cfg, "--list"); code != 0 || strings.Count(out, reason) != 2 || len(fc.merges) != 0 {
		t.Errorf("dry run: %d, merges %v\n%s", code, fc.merges, out)
	}
	if code, out, _ := run("dependabot", "-c", cfg, "--apply", "--parallel", "1"); code != 0 || !slices.Equal(slices.Sorted(slices.Values(fc.merges)), []int{23, 43, 82}) {
		t.Fatalf("apply: %d, merges %v\n%s", code, fc.merges, out)
	}

	if code, _, _ := run("unhold", "npm:typescript@5.8.0"); code != 0 {
		t.Fatal("unhold failed")
	}
	if code, out, _ := run("dependabot", "-c", cfg, "--apply", "--parallel", "1"); code != 0 || !slices.Equal(slices.Sorted(slices.Values(fc.merges)), []int{17, 23, 43, 81, 82}) {
		t.Fatalf("apply after unhold: %d, merges %v\n%s", code, fc.merges, out)
	}
}

func TestUnreadableHoldsStopTheRun(t *testing.T) {
	fc, cfg := runFixture(t)
	useHoldClock(t, testutil.T0)
	if code, _, _ := run("hold", "npm:lib@1.0.0", "--for", "1h", "--reason", "x"); code != 0 {
		t.Fatal("hold failed")
	}
	path := holdsPath(filepath.Join(os.Getenv("XDG_STATE_HOME"), "deps-handler"))
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := run("dependabot", "-c", cfg, "--apply"); code != 1 || !strings.Contains(stderr, "read holds") || len(fc.merges) != 0 {
		t.Fatalf("code %d, merges %v, stderr %q", code, fc.merges, stderr)
	}
}
