package policy

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sglavoie/deps-handler/internal/testutil"
	"github.com/sglavoie/deps-handler/pkg/github"
)

// versioned is a green PR of number on an npm Dependabot branch whose one
// commit updates deps, each "name from to kind".
func versioned(number int, deps ...string) github.PullRequest {
	var b strings.Builder
	b.WriteString("bump\n\n---\nupdated-dependencies:\n")
	for _, d := range deps {
		f := strings.Fields(d)
		fmt.Fprintf(&b, "- dependency-name: \"%s\"\n  dependency-version: %s\n  dependency-previous-version: %s\n  dependency-type: direct:development\n  update-type: version-update:semver-%s\n", f[0], f[2], f[1], f[3])
	}
	b.WriteString("...\n")
	pr := testutil.PR(number)
	pr.HeadRef = "dependabot/npm_and_yarn/" + strings.Fields(deps[0])[0] + "-" + strings.Fields(deps[0])[2]
	pr.Commits[0].Message = b.String()
	return pr
}

var tsHold = Hold{Ecosystem: "npm", Name: "TypeScript", Version: "5.8.0", Reason: "Breaks typechecking", Expires: testutil.Fetched.Add(time.Hour)}

func TestHoldKeepsTargetFromMergingFromAnyVersion(t *testing.T) {
	failing := versioned(3, "typescript 5.7.2 5.8.0 minor")
	failing.Checks = append(failing.Checks, github.Check{Name: "typecheck", State: github.CheckFailed})
	repo := testutil.Repo(
		versioned(1, "typescript 5.7.2 5.8.0 minor"),
		versioned(2, "typescript 5.6.3 5.8.0 minor"),
		failing,
		versioned(4, "typescript 5.7.2 5.8.1 minor"),
		versioned(5, "eslint 9.1.0 9.2.0 minor", "typescript 5.7.2 5.8.0 minor"),
		versioned(6, "@types/node 20.1.0 22.0.0 major"),
	)
	ds := EvaluateAfter(repo, defaultPolicy, "me", nil, nil, []Hold{tsHold})
	want := map[int]Action{1: ActionSkip, 2: ActionSkip, 3: ActionSkip, 4: ActionMerge, 5: ActionSkip, 6: ActionSkip}
	for _, d := range ds {
		if d.Action != want[d.Number] {
			t.Errorf("#%d: %s (%s), want %s", d.Number, d.Action, d.Reason, want[d.Number])
		}
		held := d.Number == 1 || d.Number == 2 || d.Number == 5
		if (d.Hold != nil) != held {
			t.Errorf("#%d: hold %v, want held %v (%s)", d.Number, d.Hold, held, d.Reason)
		}
		if held && d.Reason != "on hold: npm:TypeScript@5.8.0 until "+tsHold.Until()+" (Breaks typechecking)" {
			t.Errorf("#%d: reason %q", d.Number, d.Reason)
		}
	}
	// A PR failing anyway says so, not that it is held.
	if ds[2].Reason != "failing checks: typecheck" {
		t.Errorf("failing PR reason %q", ds[2].Reason)
	}
	// Scoped names, as npm's are, hold too.
	scoped := Hold{Ecosystem: "npm", Name: "@types/node", Version: "22.0.0", Expires: tsHold.Expires}
	if d := EvaluateAfter(repo, defaultPolicy, "me", nil, nil, []Hold{scoped})[5]; d.Hold == nil || d.Reason != "on hold: npm:@types/node@22.0.0 until "+scoped.Until() {
		t.Errorf("scoped: %+v", d)
	}
	// Held PRs are no finding: only #3 failing and #6 over the size limit.
	if fs := Diagnose(repo, defaultPolicy, ds); len(fs) != 2 || fs[0].Kind != FindingIncompatible || fs[1].Kind != FindingHeldMajor {
		t.Errorf("findings %+v", fs)
	}
}

func TestHoldMatchesEcosystemFromBranch(t *testing.T) {
	pr := versioned(1, "typescript 5.7.2 5.8.0 minor")
	pr.HeadRef = "dependabot/pip/typescript-5.8.0"
	if d := EvaluateAfter(testutil.Repo(pr), defaultPolicy, "me", nil, nil, []Hold{tsHold})[0]; d.Action != ActionMerge {
		t.Errorf("another ecosystem's package was held: %+v", d)
	}
}

func TestHoldExpires(t *testing.T) {
	repo := testutil.Repo(versioned(1, "typescript 5.7.2 5.8.0 minor"))
	for name, c := range map[string]struct {
		expires time.Time
		want    Action
	}{
		"active":         {testutil.Fetched.Add(time.Second), ActionSkip},
		"expires now":    {testutil.Fetched, ActionMerge},
		"expired before": {testutil.Fetched.Add(-time.Hour), ActionMerge},
	} {
		h := tsHold
		h.Expires = c.expires
		if d := EvaluateAfter(repo, defaultPolicy, "me", nil, nil, []Hold{h})[0]; d.Action != c.want {
			t.Errorf("%s: %s (%s), want %s", name, d.Action, d.Reason, c.want)
		}
	}
}

func TestHoldOverridesAgentApprovalWithoutAskingForIt(t *testing.T) {
	repo := testutil.Repo(versioned(1, "typescript 4.9.5 5.8.0 major"))
	asked := 0
	judge := func(Decision) *Verdict { asked++; return &Verdict{Approved: true, Agent: "claude"} }
	p := defaultPolicy
	p.AgentReview = true
	if d := Evaluate(repo, p, "me", judge)[0]; d.Action != ActionMerge || asked != 1 {
		t.Fatalf("approved major without hold: %+v", d)
	}
	asked = 0
	d := EvaluateAfter(repo, p, "me", judge, nil, []Hold{tsHold})[0]
	if d.Action != ActionSkip || d.Hold == nil || d.Verdict != nil || asked != 0 {
		t.Fatalf("held major: %+v, verdicts asked %d", d, asked)
	}
	// An update over the limit is held, not reported as held for size.
	if fs := Diagnose(repo, p, []Decision{d}); len(fs) != 0 {
		t.Errorf("findings %+v", fs)
	}
}

func TestHeldPRNeitherRebasesNorHoldsTheQueue(t *testing.T) {
	behind := func(pr github.PullRequest) github.PullRequest { pr.MergeState = "BEHIND"; return pr }
	running := versioned(1, "typescript 5.7.2 5.8.0 minor")
	running.Checks = []github.Check{{Name: "build", State: github.CheckPending}}
	repo := testutil.Repo(running, behind(versioned(2, "typescript 5.6.3 5.8.0 minor")), behind(versioned(3, "eslint 9.1.0 9.2.0 minor")))
	ds := EvaluateAfter(repo, defaultPolicy, "me", nil, nil, []Hold{tsHold})
	if ds[0].Action != ActionSkip || ds[1].Action != ActionSkip || ds[2].Action != ActionRebase {
		t.Fatalf("decisions %v %v %v: %s / %s / %s", ds[0].Action, ds[1].Action, ds[2].Action, ds[0].Reason, ds[1].Reason, ds[2].Reason)
	}
}
