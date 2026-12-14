package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sglavoie/deps-handler/pkg/config"
	"github.com/sglavoie/deps-handler/pkg/github"
	"github.com/sglavoie/deps-handler/pkg/policy"
	"github.com/sglavoie/deps-handler/pkg/report"
	"github.com/sglavoie/deps-handler/pkg/runner"
)

// canaryPoll is how often the canary's CI is read; canarySleep waits it
// out unless the run is interrupted. Tests replace both.
var (
	canaryPoll  = 30 * time.Second
	canarySleep = github.Sleep
)

// defaultCanaryTimeout is how long --canary waits for CI by default.
const defaultCanaryTimeout = 30 * time.Minute

// canaryRollout is a --canary run: one repository first, the rest once the
// commit its merge landed passes CI.
type canaryRollout struct {
	runner   *runner.Runner
	client   github.CanaryClient
	canary   config.Repo
	rest     []config.Repo
	timeout  time.Duration
	status   *report.Status
	progress func(runner.RepoResult)
	// note prints a line about the rollout beside the report.
	note func(string)
	// apply is the command that applies the previewed rollout.
	apply string
}

// run processes the canary, waits for its CI when applying, then the other
// repositories. It returns the results so far and, when the rollout
// stopped early, why.
func (c canaryRollout) run(ctx context.Context) ([]runner.RepoResult, error) {
	r := c.runner
	r.DefaultBranchOnly = true
	results := r.Run(ctx, []config.Repo{c.canary}, c.progress)
	r.DefaultBranchOnly = false
	if len(results) == 0 {
		return results, fmt.Errorf("interrupted before canary %s ran; nothing was merged", c.canary.FullName())
	}
	res := results[0]
	if !r.Apply {
		rest := r.Continue(ctx, c.rest, c.progress)
		c.note(c.preview(res, rest))
		return append(results, rest...), nil
	}
	var merged []runner.Event
	for _, ev := range res.Events {
		if ev.Kind == runner.EventMerged {
			merged = append(merged, ev)
		}
	}
	skipped := fmt.Sprintf("the rest of the rollout (%s) was skipped", repoCount(len(c.rest)))
	if len(merged) == 0 {
		return results, fmt.Errorf("canary %s: %s; %s", c.canary.FullName(), canaryBlocked(res, true), skipped)
	}
	skipped += "; once " + c.canary.FullName() + " is fixed or verified, run again without --canary to roll out to the rest"
	landed := "canary " + c.canary.FullName() + " " + prList(merged) + " already merged and stays merged"
	if res.Failed() {
		return results, fmt.Errorf("%s, but the canary run failed: %s; %s", landed, failure(res), skipped)
	}
	for _, ev := range merged {
		oid, err := github.Again(ctx, r.PollInterval, canarySleep, func() (string, error) {
			return c.client.MergeCommit(ctx, c.canary.Owner, c.canary.Name, ev.Number)
		})
		if err != nil {
			return results, fmt.Errorf("%s, but the commit #%d landed could not be read: %w; %s", landed, ev.Number, err, skipped)
		}
		if err := c.watch(ctx, ev.Number, oid); err != nil {
			return results, fmt.Errorf("%s, but %w; %s", landed, err, skipped)
		}
		c.note(fmt.Sprintf("canary %s #%d: CI passed on %s, the commit it landed; continuing the rollout", c.canary.FullName(), ev.Number, shortOID(oid)))
	}
	return append(results, r.Continue(ctx, c.rest, c.progress)...), nil
}

// watch waits until CI on commit oid passes, fails, or runs out of time.
// A pass must be seen twice in a row, a poll apart, so a check that
// registers late is not missed.
func (c canaryRollout) watch(ctx context.Context, number int, oid string) error {
	polls := max(1, int(c.timeout/canaryPoll))
	what := fmt.Sprintf("CI on %s (#%d)", shortOID(oid), number)
	lastPass := ""
	for i := 0; ; i++ {
		checks, complete, err := c.client.CommitChecks(ctx, c.canary.Owner, c.canary.Name, oid)
		if ctx.Err() != nil {
			return fmt.Errorf("interrupted while waiting for %s", what)
		}
		state, detail := judgeCanaryChecks(checks, complete, err)
		switch state {
		case github.CheckFailed:
			return fmt.Errorf("%s failed: %s", what, detail)
		case github.CheckPassed:
			if detail == lastPass {
				return nil
			}
			lastPass = detail
		default:
			lastPass = ""
		}
		if i >= polls {
			return fmt.Errorf("%s did not pass within %s (%s)", what, c.timeout, detail)
		}
		c.status.Set(fmt.Sprintf("waiting for canary %s on %s · %s", what, c.canary.FullName(), detail))
		if err := canarySleep(ctx, canaryPoll); err != nil {
			return fmt.Errorf("interrupted while waiting for %s", what)
		}
	}
}

// judgeCanaryChecks says whether checks, as read from a commit, show CI
// passed, failed or still pending, and why. Pending covers anything that
// cannot establish a pass: no checks yet, an incomplete or unreadable
// list, a state not known.
func judgeCanaryChecks(checks []github.PRCheck, complete bool, err error) (github.CheckState, string) {
	switch {
	case err != nil:
		return github.CheckPending, "checks could not be read: " + err.Error()
	case !complete:
		return github.CheckPending, "the check list is incomplete"
	case len(checks) == 0:
		return github.CheckPending, "no checks yet"
	}
	plain := make([]github.Check, len(checks))
	for i, c := range checks {
		plain[i] = c.Check
	}
	var failed, pending, passed []string
	for _, c := range policy.LatestChecks(plain) {
		switch c.State {
		case github.CheckFailed, github.CheckStale:
			failed = append(failed, c.Name)
		case github.CheckPassed:
			passed = append(passed, c.Name)
		case github.CheckSkipped:
		default:
			pending = append(pending, c.Name)
		}
	}
	switch {
	case len(failed) > 0:
		return github.CheckFailed, "failing: " + strings.Join(failed, ", ")
	case len(pending) > 0:
		return github.CheckPending, fmt.Sprintf("%d of %d checks pending", len(pending), len(pending)+len(passed))
	case len(passed) == 0:
		return github.CheckPending, "no check has passed yet, only skipped ones"
	}
	slices.Sort(passed)
	return github.CheckPassed, "passed: " + strings.Join(passed, ", ")
}

// preview describes, for a dry run, what --apply would do with the canary.
func (c canaryRollout) preview(canary runner.RepoResult, rest []runner.RepoResult) string {
	var first []string
	for _, d := range canary.Decisions {
		if d.Action == policy.ActionMerge {
			first = append(first, fmt.Sprintf("#%d", d.Number))
		}
	}
	if len(first) == 0 || canary.Error != "" {
		return fmt.Sprintf("canary %s: --apply would stop here, %s, and leave the other %s untouched", canary.Repo, canaryBlocked(canary, false), repoCount(len(c.rest)))
	}
	var after []string
	for _, res := range rest {
		for _, d := range res.Decisions {
			if d.Action == policy.ActionMerge {
				after = append(after, fmt.Sprintf("%s#%d", res.Repo, d.Number))
			}
		}
	}
	waits := "no other merge waits on it now"
	if len(after) > 0 {
		waits = fmt.Sprintf("then, with fresh checks, would merge %d PR(s) that wait on it: %s", len(after), strings.Join(after, ", "))
	}
	return fmt.Sprintf("canary %s: --apply would merge %s first and wait up to %s for CI to pass on the commit it lands on the default branch, before touching the other %s; %s\nto start it: %s",
		canary.Repo, strings.Join(first, ", "), c.timeout, repoCount(len(c.rest)), waits, c.apply)
}

// canaryBlocked says why the canary repository has no PR to merge.
func canaryBlocked(res runner.RepoResult, applied bool) string {
	switch {
	case res.Error != "":
		return "it could not be processed: " + res.Error
	case len(res.Decisions) == 0:
		return fmt.Sprintf("no open PR into its default branch updates only %s", res.Target)
	case applied && res.Policy.Mode == config.ModeReport:
		return "its policy sets mode: report, so nothing merges there"
	}
	var why []string
	for _, d := range res.Decisions {
		why = append(why, fmt.Sprintf("#%d %s: %s", d.Number, d.Action, d.Reason))
	}
	return "no eligible PR (" + strings.Join(why, "; ") + ")"
}

// failure describes why a canary repository's run failed.
func failure(res runner.RepoResult) string {
	var why []string
	if res.Error != "" {
		why = append(why, res.Error)
	}
	for _, ev := range res.Events {
		if ev.Kind == runner.EventMergeFailed || ev.Kind == runner.EventRebaseFailed {
			why = append(why, fmt.Sprintf("#%d %s: %s", ev.Number, ev.Kind, ev.Detail))
		}
	}
	return strings.Join(why, "; ")
}

func prList(events []runner.Event) string {
	var s []string
	for _, ev := range events {
		s = append(s, fmt.Sprintf("#%d", ev.Number))
	}
	return strings.Join(s, ", ")
}

func repoCount(n int) string {
	if n == 1 {
		return "1 repository"
	}
	return fmt.Sprintf("%d repositories", n)
}

func shortOID(oid string) string { return oid[:min(len(oid), 10)] }

// splitCanary finds the --canary repository among selected and returns it
// and the others, in their order.
func splitCanary(selected []config.Repo, name string) (config.Repo, []config.Repo, error) {
	i := slices.IndexFunc(selected, func(r config.Repo) bool { return strings.EqualFold(r.FullName(), name) })
	if i < 0 {
		return config.Repo{}, nil, fmt.Errorf("--canary %s is not one of the selected repositories", name)
	}
	return selected[i], slices.Delete(slices.Clone(selected), i, i+1), nil
}

var errNoCanaryClient = errors.New("--canary: this GitHub client cannot read merge commits and their checks")
