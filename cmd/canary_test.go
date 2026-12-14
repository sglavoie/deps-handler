package cmd

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sglavoie/deps-handler/internal/testutil"
	"github.com/sglavoie/deps-handler/pkg/github"
)

// canaryClient records every GitHub operation in order, and serves the
// canary's landed commit and a script of check lists read from it, the
// last one repeated.
type canaryClient struct {
	*fakeClient
	mu     sync.Mutex
	ops    []string
	checks [][]github.PRCheck
	reads  int
}

func (c *canaryClient) log(op string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ops = append(c.ops, op)
}

func (c *canaryClient) FetchRepo(ctx context.Context, owner, name string) (*github.Repo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ops = append(c.ops, "fetch "+owner+"/"+name)
	return c.fakeClient.FetchRepo(ctx, owner, name)
}

func (c *canaryClient) Merge(ctx context.Context, owner, name string, n int, method, head string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ops = append(c.ops, fmt.Sprintf("merge %s/%s#%d", owner, name, n))
	return c.fakeClient.Merge(ctx, owner, name, n, method, head)
}

func (c *canaryClient) PullRequestState(ctx context.Context, owner, name string, n int) (github.PRState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fakeClient.PullRequestState(ctx, owner, name, n)
}

func (c *canaryClient) Comment(_ context.Context, owner, name string, n int, _ string) error {
	c.log(fmt.Sprintf("comment %s/%s#%d", owner, name, n))
	return nil
}

func (c *canaryClient) MergeCommit(_ context.Context, owner, name string, n int) (string, error) {
	c.log(fmt.Sprintf("merge-commit %s/%s#%d", owner, name, n))
	return fmt.Sprintf("landed%d", n), nil
}

func (c *canaryClient) CommitChecks(_ context.Context, owner, name, oid string) ([]github.PRCheck, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ops = append(c.ops, "checks "+owner+"/"+name+"@"+oid)
	checks := c.checks[min(c.reads, len(c.checks)-1)]
	c.reads++
	return checks, true, nil
}

func checksOf(states ...github.CheckState) []github.PRCheck {
	checks := []github.PRCheck{}
	for i, s := range states {
		checks = append(checks, github.PRCheck{Check: github.Check{Name: fmt.Sprintf("ci-%d", i), State: s}})
	}
	return checks
}

// canaryFixture serves typescript 5.8.0 PRs into main: acme/api #42, listed
// last in the config, acme/web #81 and acme/docs #9. Sleeps are logged and
// take no time.
func canaryFixture(t *testing.T, checks ...[]github.PRCheck) (*canaryClient, string) {
	t.Helper()
	repo := func(n int) *github.Repo {
		pr := updatePR(n, tsBranch, "", nil, "typescript 5.7.2 5.8.0 minor")
		pr.BaseRef = "main"
		r := testutil.Repo(pr)
		r.DefaultBranch = "main"
		return r
	}
	cc := &canaryClient{fakeClient: &fakeClient{repos: map[string]*github.Repo{
		"acme/web": repo(81), "acme/docs": repo(9), "acme/api": repo(42),
	}}, checks: checks}
	oldClient := newClient
	newClient = func() (github.Client, error) { return cc, nil }
	t.Cleanup(func() { newClient = oldClient })
	oldPoll, oldSleep := canaryPoll, canarySleep
	canaryPoll = 30 * time.Second
	canarySleep = func(ctx context.Context, d time.Duration) error {
		cc.log("sleep " + d.String())
		return ctx.Err()
	}
	t.Cleanup(func() { canaryPoll, canarySleep = oldPoll, oldSleep })
	useHoldClock(t, testutil.T0)
	return cc, writeConfig(t, "repos:\n  - acme/web\n  - acme/docs\n  - acme/api\n")
}

// othersTouched is the index of the first operation on a repository other
// than the canary, or -1.
func (c *canaryClient) othersTouched() int {
	return slices.IndexFunc(c.ops, func(op string) bool { return !strings.Contains(op, "acme/api") && !strings.HasPrefix(op, "sleep") })
}

func TestCanaryReleasesBatchOnlyAfterLandedCommitPasses(t *testing.T) {
	// No checks yet, then one pending, then green: a pass is only taken
	// once it is read twice.
	cc, cfg := canaryFixture(t, checksOf(), checksOf(github.CheckPassed, github.CheckPending), checksOf(github.CheckPassed, github.CheckPassed))
	code, out, stderr := run("dependabot", "-c", cfg, "--package", "npm:typescript@5.8.0", "--canary", "acme/api", "--apply", "--list")
	t.Log("\n" + out + stderr + strings.Join(cc.ops, "\n"))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	want := []string{
		"fetch acme/api", "merge acme/api#42", "fetch acme/api", "merge-commit acme/api#42",
		"checks acme/api@landed42", "sleep 30s",
		"checks acme/api@landed42", "sleep 30s",
		"checks acme/api@landed42", "sleep 30s",
		"checks acme/api@landed42",
	}
	if !slices.Equal(cc.ops[:len(want)], want) {
		t.Fatalf("canary stage:\n got %q\nwant %q", cc.ops[:min(len(cc.ops), len(want))], want)
	}
	if i := cc.othersTouched(); i != len(want) {
		t.Errorf("other repositories touched at %d, before CI passed", i)
	}
	if !slices.Equal(cc.merges, []int{42, 81, 9}) && !slices.Equal(cc.merges, []int{42, 9, 81}) {
		t.Errorf("merges %v", cc.merges)
	}
	if !strings.Contains(out, "CI passed on landed42") {
		t.Errorf("output lacks the canary note:\n%s", out)
	}
}

func TestCanaryStopsWhenCIDoesNotPass(t *testing.T) {
	for _, c := range []struct {
		name   string
		checks []github.PRCheck
		want   string
	}{
		{"pending", checksOf(github.CheckPassed, github.CheckPending), "did not pass within 2m0s (1 of 2 checks pending)"},
		{"failed", checksOf(github.CheckPassed, github.CheckFailed), "CI on landed42 (#42) failed: failing: ci-1"},
		{"empty", checksOf(), "did not pass within 2m0s (no checks yet)"},
		{"skipped only", checksOf(github.CheckSkipped), "no check has passed yet"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cc, cfg := canaryFixture(t, c.checks)
			code, out, stderr := run("dependabot", "-c", cfg, "--package", "npm:typescript@5.8.0", "--canary", "acme/api", "--canary-timeout", "2m", "--apply", "--list")
			if code != 1 {
				t.Fatalf("exit %d\n%s%s", code, out, stderr)
			}
			for _, want := range []string{c.want, "canary acme/api #42 already merged and stays merged", "the rest of the rollout (2 repositories) was skipped", "run again without --canary"} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr lacks %q:\n%s", want, stderr)
				}
			}
			if i := cc.othersTouched(); i >= 0 || !slices.Equal(cc.merges, []int{42}) {
				t.Errorf("others touched at %d, merges %v:\n%s", i, cc.merges, strings.Join(cc.ops, "\n"))
			}
			if c.name == "pending" && strings.Count(strings.Join(cc.ops, "\n"), "checks ") != 5 {
				t.Errorf("want 5 reads in 2m at 30s:\n%s", strings.Join(cc.ops, "\n"))
			}
		})
	}
}

func TestCanaryWithoutEligiblePRStopsBeforeAnyWrite(t *testing.T) {
	t.Run("held", func(t *testing.T) {
		cc, cfg := canaryFixture(t, checksOf(github.CheckPassed))
		if code, _, stderr := run("hold", "npm:typescript@5.8.0", "--for", "7d", "--reason", "Breaks typechecking"); code != 0 {
			t.Fatal(stderr)
		}
		code, _, stderr := run("dependabot", "-c", cfg, "--package", "npm:typescript@5.8.0", "--canary", "acme/api", "--apply")
		if code != 1 || !strings.Contains(stderr, "#42 skip: on hold") || !strings.Contains(stderr, "was skipped") {
			t.Fatalf("exit %d: %s", code, stderr)
		}
		if len(cc.merges) != 0 || cc.othersTouched() >= 0 {
			t.Errorf("merges %v, ops %q", cc.merges, cc.ops)
		}
	})
	t.Run("not into the default branch", func(t *testing.T) {
		cc, cfg := canaryFixture(t, checksOf(github.CheckPassed))
		cc.repos["acme/api"].PullRequests[0].BaseRef = "release"
		code, _, stderr := run("dependabot", "-c", cfg, "--package", "npm:typescript@5.8.0", "--canary", "acme/api", "--apply")
		if code != 1 || !strings.Contains(stderr, "no open PR into its default branch updates only npm:typescript@5.8.0") {
			t.Fatalf("exit %d: %s", code, stderr)
		}
		if len(cc.merges) != 0 || cc.othersTouched() >= 0 {
			t.Errorf("merges %v, ops %q", cc.merges, cc.ops)
		}
	})
	t.Run("not selected", func(t *testing.T) {
		cc, cfg := canaryFixture(t, checksOf(github.CheckPassed))
		code, _, stderr := run("dependabot", "-c", cfg, "--package", "npm:typescript@5.8.0", "--canary", "acme/api", "--repo", "acme/web", "--apply")
		if code != 2 || !strings.Contains(stderr, "--canary acme/api is not one of the selected repositories") || len(cc.ops) != 0 {
			t.Fatalf("exit %d: %s %q", code, stderr, cc.ops)
		}
	})
}

func TestCanaryDryRunPreviewsWithoutWaiting(t *testing.T) {
	cc, cfg := canaryFixture(t, checksOf(github.CheckPending))
	code, out, stderr := run("dependabot", "-c", cfg, "--package", "npm:typescript@5.8.0", "--canary", "acme/api", "--list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if len(cc.merges) != 0 || slices.ContainsFunc(cc.ops, func(op string) bool {
		return !strings.HasPrefix(op, "fetch ")
	}) {
		t.Fatalf("dry run made %q", cc.ops)
	}
	if cc.ops[0] != "fetch acme/api" {
		t.Errorf("canary not first: %q", cc.ops)
	}
	for _, want := range []string{
		"canary acme/api: --apply would merge #42 first and wait up to 30m0s",
		"would merge 2 PR(s) that wait on it: acme/web#81, acme/docs#9",
		"--package npm:typescript@5.8.0 --canary acme/api --apply\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestCanaryFlagNeedsExactPackage(t *testing.T) {
	_, cfg := canaryFixture(t, checksOf(github.CheckPassed))
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--canary", "acme/api"}, "--canary needs --package"},
		{[]string{"-p", "npm:typescript@5.8.0", "--canary", "api"}, "OWNER/REPO"},
		{[]string{"-p", "npm:typescript@5.8.0", "--canary-timeout", "1m"}, "--canary-timeout needs --canary"},
	} {
		if code, _, stderr := run(append([]string{"dependabot", "-c", cfg}, c.args...)...); code != 2 || !strings.Contains(stderr, c.want) {
			t.Errorf("%v: %d %q; want 2 with %q", c.args, code, stderr, c.want)
		}
	}
}

func TestJudgeCanaryChecksSupersededRun(t *testing.T) {
	// A rerun that passed replaces the failed run of the same workflow.
	run := func(suite int64, s github.CheckState) github.PRCheck {
		return github.PRCheck{Check: github.Check{Name: "test", State: s, Suite: suite, App: 1, Workflow: 2, Event: "push"}}
	}
	if state, detail := judgeCanaryChecks([]github.PRCheck{run(1, github.CheckFailed), run(2, github.CheckPassed)}, true, nil); state != github.CheckPassed {
		t.Errorf("%s %s", state, detail)
	}
	if state, _ := judgeCanaryChecks(checksOf(github.CheckPassed), false, nil); state != github.CheckPending {
		t.Errorf("an incomplete list passed")
	}
}
