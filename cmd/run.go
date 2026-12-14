package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/cli/go-gh/v2/pkg/auth"
	"github.com/sglavoie/deps-handler/pkg/config"
	"github.com/sglavoie/deps-handler/pkg/github"
	"github.com/sglavoie/deps-handler/pkg/policy"
	"github.com/sglavoie/deps-handler/pkg/report"
	"github.com/sglavoie/deps-handler/pkg/review"
	"github.com/sglavoie/deps-handler/pkg/runner"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func newDependabotCmd() *cobra.Command { return newDependabotView(false) }

func newStatusCmd() *cobra.Command { return newDependabotView(true) }

// The compact status view shares the dry-run path, but exposes no flags
// that enable writes or reviews.
func newDependabotView(compact bool) *cobra.Command {
	var output *outputFormat
	var (
		apply      bool
		markdown   bool
		repos      []string
		owners     []string
		allRepos   bool
		reviews    bool
		allowMajor bool
		postReview bool
		agentName  string
		maxReviews int
		open       bool
		byPackage  bool
		packages   []string
		targets    []string
		target     *policy.Hold
		canary     string
		canaryWait = defaultCanaryTimeout
		parallel   = runner.DefaultParallel
		reviewPar  = runner.DefaultReviewParallel
	)
	c := &cobra.Command{
		Example: `  deps-handler dependabot
  deps-handler dependabot --apply
  deps-handler dependabot --review --apply
  deps-handler dependabot --package npm:typescript@5.8.0 --canary acme/api --apply`,
		Use:   "dependabot",
		Short: "Evaluate Dependabot PRs and, with --apply, merge the safe ones",
		Long: `Evaluate every open Dependabot PR in the configured repositories.

Without --apply this is a dry run: it reports what would be merged or
rebased and what needs fixing, and changes nothing. With --apply it merges
safe PRs one at a time per repository and comments "@dependabot rebase" on
safe PRs that are behind their base branch. Up to --parallel repositories
are processed at once; the report keeps the config order.

With --review, --agent, or --allow-major, an AI agent judges the PRs the policy alone
would not merge because of their size: updates over max_update_type and
updates of unknown size, once everything else about them is safe. The
agent only reads a checkout of the PR; an update it approves is merged
like any other, after every check has been made again. Verdicts are
cached, so a scheduled run does not pay twice for the same update. A dry
run reviews too, and shows what would be merged. Up to --review-parallel
agents run at once. --allow-major is an explicit way to request this review
path for major updates; it never bypasses agent approval, agent_review: false,
or the other merge checks. Add --post-review to post each verdict on its
PR before acting on it; without it, nothing about a review reaches GitHub.

With --repo, only the named repositories run, and with --owner only those
of the named owners; given both, --repo names repositories of those
owners. --owner leaves out repositories set to skip: true, which --repo
runs when named. --include-skipped runs those as well, alone
or with --owner.

With --package ECOSYSTEM:NAME@VERSION, only the PRs that update to that
one release are handled, as "hold" names it: from any version, with
ecosystem aliases and scoped names such as npm:@types/node@22.0.0, and
not a later version such as 5.8.1. A grouped PR qualifies only when every
update it proposes is that release, and a PR whose updates or ecosystem
Dependabot's metadata and branch name do not give is left out. The other
PRs are never read into the run: nothing reviews, comments on, rebases or
merges them, and they use none of --max-reviews. Matching PRs still meet
the policy, holds and agent reviews as usual. One release per run.

With --canary OWNER/REPO beside --package, that one selected repository
goes first, whatever its place in the config: its PRs into the default
branch for the release are handled as usual, holds, reviews and checks
included. With --apply, once one merged, the other repositories wait,
untouched, for CI on the exact commit the merge landed on the default
branch. CI passes when every check and status on that commit has
finished, none failed, at least one passed, and the same result is read
twice in a row, a poll (30s) apart. No checks, pending ones, or a list
that cannot be read are not a pass. The wait is up to --canary-timeout
(30m by default), and Ctrl-C stops it. Once CI passes, the other
repositories run as usual, checked afresh. If the canary has no PR to
merge, fails to merge, or its CI fails, times out or cannot be confirmed,
the run stops and exits 1 without touching the others; a merged canary
stays merged. Without --apply, the run shows what the canary would merge
and which merges elsewhere would wait on it, and waits for nothing.

With --open, repositories without open Dependabot PRs are left out of the
report; ones that could not be processed are still shown.

PRs updating a release "hold" names are skipped, neither reviewed nor
rebased, until the hold expires or "unhold" lifts it; see "holds".

With --markdown, each repository's section is printed as GitHub Markdown,
as an issue body would hold it, and no summary follows.

Exits 1 if a repository could not be processed, a merge or rebase request
failed, an agent review could not be done or the report could not be written;
2 when the command line is
wrong, including a --repo the config does not list or an --owner it has
no repository of; and 130 when interrupted.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			started := time.Now()
			format, formatErr := output.resolve(cmd)
			if formatErr != nil {
				return formatErr
			}
			// Flags first: a mistake in the command line is reported
			// before anything in the config.
			// An empty --agent, as an unset variable gives, must not turn
			// reviews off.
			if cmd.Flags().Changed("agent") && strings.TrimSpace(agentName) == "" {
				return usageError{errors.New("--agent needs an agent name")}
			}
			wantReviews := reviews || agentName != "" || allowMajor
			if cmd.Flags().Changed("max-reviews") && !wantReviews {
				return usageError{errors.New("--max-reviews needs --review, --agent, or --allow-major")}
			}
			if maxReviews < 0 {
				return usageError{errors.New("--max-reviews must not be negative")}
			}
			if postReview && !wantReviews {
				return usageError{errors.New("--post-review needs --review, --agent, or --allow-major")}
			}
			if cmd.Flags().Changed("review-parallel") && !wantReviews {
				return usageError{errors.New("--review-parallel needs --review, --agent, or --allow-major")}
			}
			if parallel < 1 {
				return usageError{errors.New("--parallel must be at least 1")}
			}
			if reviewPar < 1 {
				return usageError{errors.New("--review-parallel must be at least 1")}
			}
			if agentName != "" && !config.ValidAgent(strings.ToLower(agentName)) {
				return usageError{fmt.Errorf("unknown agent %q (want %s)", agentName, config.AgentList())}
			}
			if err := checkSelection(cmd, repos, owners); err != nil {
				return err
			}
			if !compact && cmd.Flags().Changed("package") {
				if len(targets) != 1 {
					return usageError{errors.New("--package takes one release per run")}
				}
				h, err := parseHoldSpec(targets[0])
				if err != nil {
					return usageError{fmt.Errorf("--package: %w", err)}
				}
				target = &h
			}
			if compact && cmd.Flags().Changed("package") {
				if len(packages) == 0 || gaveEmpty(cmd, "package") {
					return usageError{errors.New("--package needs a package name")}
				}
				for i := range packages {
					if packages[i] = strings.TrimSpace(packages[i]); packages[i] == "" || strings.HasSuffix(packages[i], ":") {
						return usageError{errors.New("--package has an empty package name")}
					}
				}
				if byPackage {
					return usageError{errors.New("--by-package and --package cannot be used together; --package already groups by update")}
				}
			}
			if cmd.Flags().Changed("canary") {
				if target == nil {
					return usageError{errors.New("--canary needs --package ECOSYSTEM:NAME@VERSION")}
				}
				if owner, name, ok := strings.Cut(strings.TrimSpace(canary), "/"); !ok || owner == "" || name == "" || strings.Contains(name, "/") {
					return usageError{fmt.Errorf("--canary takes one repository as OWNER/REPO, not %q", canary)}
				}
				canary = strings.TrimSpace(canary)
			}
			if cmd.Flags().Changed("canary-timeout") && canary == "" {
				return usageError{errors.New("--canary-timeout needs --canary")}
			}
			if canaryWait <= 0 {
				return usageError{errors.New("--canary-timeout must be positive")}
			}
			if (byPackage || len(packages) > 0) && format == "json" {
				return usageError{errors.New("--by-package and --package print text only; status --json gives the full results to group")}
			}
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			selected, err := filterRepos(cfg, repos, owners, allRepos)
			if err != nil {
				// A repo the config lacks is a mistake of the command
				// line, not of the config.
				return usageError{err}
			}
			var canaryRepo config.Repo
			var others []config.Repo
			if canary != "" && len(selected) > 0 {
				if canaryRepo, others, err = splitCanary(selected, canary); err != nil {
					return usageError{err}
				}
			}
			if len(selected) == 0 {
				if len(owners) > 0 {
					return errors.New("every repo of the named owners has skip: true; name one with --repo or add --include-skipped to run them")
				}
				return errors.New("every configured repo has skip: true; name one with --repo or add --include-skipped to run them")
			}
			var agent review.Agent
			switch {
			case wantReviews && !slices.ContainsFunc(selected, config.Repo.MayReview):
				// No repo would use the agent, so neither require it
				// installed nor take the review lock. A repo whose
				// agent_review comes from the defaults is not one: its
				// policy files may turn reviews on.
				fmt.Fprintln(cmd.ErrOrStderr(), "note: no agent reviews: every selected repo sets agent_review: false")
			case wantReviews:
				if agent, err = newAgent(cfg.Agent, agentName); err != nil {
					return err
				}
			}
			// SIGHUP too: an agent runs in a process group of its own, so
			// the hangup of the terminal would kill deps-handler and leave
			// the agent running rather than kill it.
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
			defer stop()
			// The first signal starts an orderly stop; once it has, the
			// signals act as they normally do, so a second one kills the
			// process should that stop hang.
			context.AfterFunc(ctx, stop)

			status := report.NewStatus(ctx, cmd.ErrOrStderr())
			defer status.Close()
			status.Set("connecting to GitHub")

			client, err := newClient()
			if err != nil {
				return err
			}
			viewer, err := github.Again(ctx, 3*time.Second, nil, func() (string, error) { return client.Viewer(ctx) })
			if err != nil {
				if ctx.Err() != nil {
					return errInterrupted
				}
				return err
			}

			out := cmd.OutOrStdout()
			var outputErr error
			var progress func(runner.RepoResult)
			if markdown {
				progress = func(r runner.RepoResult) {
					if outputErr == nil && (!open || report.HasPRs(r)) {
						outputErr = status.WithOutput(func() error { return report.Markdown(out, apply, r) })
					}
				}
			} else if format != "json" && !compact {
				progress = func(r runner.RepoResult) {
					if outputErr == nil && (!open || report.HasPRs(r)) {
						if format == "list" {
							outputErr = status.WithOutput(func() error { return report.Repo(out, apply, r) })
						} else {
							outputErr = status.WithOutput(func() error { return report.RepoTable(out, apply, r) })
						}
					}
				}
			}
			r := runner.New(client, viewer, apply)
			r.Parallel, r.ReviewParallel = parallel, reviewPar
			r.Target = target
			if r.Holds, _, err = loadHolds(holdClock()); err != nil {
				return err
			}
			if agent != nil {
				r.PostReviews = postReview
				release, err := setupReviews(r, cfg, agent, client, maxReviews)
				if err != nil {
					return err
				}
				defer release()
				if msg := r.Verdicts.TakeRecovered(); msg != "" {
					r.Warn(msg)
				}
			}
			r.Activity = runnerActivity(status, len(selected), r.AgentName)
			status.Set(fmt.Sprintf("processing repositories · 0/%d repos", len(selected)))
			next := withRepoSelection(command("dependabot"), repos, owners, allRepos)
			if target != nil {
				next += " --package " + shellQuote(target.String())
			}
			if canary != "" {
				next += " --canary " + shellQuote(canary)
				if cmd.Flags().Changed("canary-timeout") {
					next += " --canary-timeout " + canaryWait.String()
				}
			}
			var results []runner.RepoResult
			var canaryErr error
			var notes []string
			if canary == "" {
				results = r.Run(ctx, selected, progress)
			} else {
				cc, ok := client.(github.CanaryClient)
				if !ok {
					return errNoCanaryClient
				}
				rollout := canaryRollout{runner: r, client: cc, canary: canaryRepo, rest: others, timeout: canaryWait, status: status, progress: progress, apply: strings.Replace(next, command("dependabot"), displayCommand("dependabot"), 1) + " --apply",
					note: func(s string) { notes = append(notes, s) }}
				results, canaryErr = rollout.run(ctx)
			}
			status.Close()
			if outputErr != nil {
				return outputErr
			}
			// Notes go beside the text report; JSON and Markdown keep stdout
			// to themselves.
			noteOut := out
			if format == "json" || markdown || compact {
				noteOut = cmd.ErrOrStderr()
			}
			for _, n := range notes {
				if _, err := fmt.Fprintln(noteOut, n); err != nil {
					return err
				}
			}
			shown := results
			if open {
				shown = slices.DeleteFunc(slices.Clone(results), func(r runner.RepoResult) bool { return !report.HasPRs(r) })
			}
			switch {
			case format == "json":
				if err := report.JSON(out, apply, shown); err != nil {
					return err
				}
			case len(packages) > 0:
				diagnose := func(repo string, number int) string {
					return displayCommand(fmt.Sprintf("pr diagnose %s#%d", repo, number))
				}
				if err := report.PackageDetail(out, shown, packages, diagnose); err != nil {
					return err
				}
			case byPackage:
				detail := func(pkg string) string {
					return withRepoSelection(displayCommand("status"), nil, owners, false) + " --package " + shellQuote(pkg)
				}
				if err := report.PackageOverview(out, shown, detail); err != nil {
					return err
				}
			case compact:
				if err := report.Overview(out, shown, len(results)-len(shown), next); err != nil {
					return err
				}
			case !markdown:
				if target != nil {
					scope := fmt.Sprintf("only PRs updating every dependency to %s were considered", report.Plain(target.String()))
					if !apply {
						scope += "; --apply acts on these alone"
					}
					if _, err := fmt.Fprintln(out, scope); err != nil {
						return err
					}
				}
				var elapsed []time.Duration
				if format != "list" {
					elapsed = []time.Duration{time.Since(started)}
				}
				if err := report.SummaryWithCommand(out, apply, shown, len(results)-len(shown), next+" --open", elapsed...); err != nil {
					return err
				}
			}
			if canaryErr != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), "deps-handler:", canaryErr)
				if ctx.Err() != nil {
					return errInterrupted
				}
				return exitError{code: 1}
			}
			if ctx.Err() != nil {
				return errInterrupted
			}
			for _, r := range results {
				if r.Failed() {
					return exitError{code: 1}
				}
			}
			return nil
		},
	}
	if compact {
		open = true
		c.Use = "status"
		c.Short = "Show a read-only summary of open Dependabot PRs"
		c.Long = `Evaluate configured repositories without agent reviews or GitHub writes.
Show one line per repository with open Dependabot PRs, totals and a next
command. Repositories with errors or warnings remain visible. JSON uses
the same result schema as dependabot --open --json.

With --owner, only the configured repositories of the named owners are
shown, leaving out those set to skip: true; the next command keeps the
same --owner selection.

A PR kept back by a dependency hold (see "holds") counts as held, and each
such hold is listed with its expiry, reason and PRs.

With --by-package, the same PRs are grouped by the update they propose:
one row per package and version transition, with its PRs in the four
buckets and the distinct repositories counted apart, widest failure first.
With --package NAME (or ecosystem:name, repeatable), each transition of
that package is listed PR by PR, with failing checks, hold reasons, and the
failing checks two or more repositories share. A PR of a grouped update is
listed under each package it updates; one without dependency metadata is
listed apart, never matched by its title. The ecosystem comes from
Dependabot's branch name; "?" marks an ecosystem or version Dependabot did
not give. Both views are text: --list and --table print the same, and
--json is refused with them.

Exits 1 if a repository could not be read, 2 for an --owner the config has
no repository of or another command line mistake.`
		c.Example = "  deps-handler status\n  deps-handler status --owner acme --by-package\n  deps-handler status --package npm:typescript\n  deps-handler status --json"
		output = addOutputFlags(c, false)
		c.Flags().StringSliceVar(&owners, "owner", nil, "only show the configured repos of these owners (repeatable)")
		keepEmpty(c, "owner")
		_ = c.RegisterFlagCompletionFunc("owner", completeFromConfig(func(r config.Repo) string { return r.Owner }))
		c.Flags().BoolVar(&byPackage, "by-package", false, "group open PRs by the package update they propose")
		c.Flags().StringSliceVarP(&packages, "package", "p", nil, "show each PR updating these packages, as name or ecosystem:name (repeatable)")
		keepEmpty(c, "package")
		c.Flags().Lookup("table").Usage = "print the compact text summary (default)"
		c.Flags().Lookup("list").Usage = "print the compact text summary"
		return c
	}
	c.Flags().BoolVar(&apply, "apply", false, "merge safe PRs and request rebases (default is a dry run)")
	output = addOutputFlags(c, false)
	c.Flags().BoolVar(&markdown, "markdown", false, "print each repository's section as GitHub Markdown")
	c.Flags().StringSliceVarP(&repos, "repo", "r", nil, "only handle these repos (owner/name or name; repeatable)")
	c.Flags().StringSliceVar(&owners, "owner", nil, "only handle the configured repos of these owners (repeatable)")
	keepEmpty(c, "repo", "owner")
	c.Flags().BoolVar(&allRepos, "include-skipped", false, "also handle repos set to skip: true")
	c.Flags().BoolVar(&reviews, "review", false, "let an AI agent judge updates over max_update_type and of unknown size")
	c.Flags().BoolVar(&allowMajor, "allow-major", false, "let an AI agent approve major updates (implies --review; --apply merges approved PRs)")
	c.Flags().StringVar(&agentName, "agent", "", "agent to review with: "+config.AgentList()+" (default from config; implies --review)")
	c.Flags().StringArrayVarP(&targets, "package", "p", nil, "only handle PRs whose every update is exactly `ECOSYSTEM:NAME@VERSION`")
	c.Flags().StringVar(&canary, "canary", "", "with --package, roll out to this `OWNER/REPO` first and go on only once its post-merge CI passes")
	c.Flags().DurationVar(&canaryWait, "canary-timeout", defaultCanaryTimeout, "most time to wait for the --canary repository's CI")
	_ = c.RegisterFlagCompletionFunc("canary", completeFromConfig(func(r config.Repo) string { return r.FullName() }))
	c.Flags().BoolVar(&open, "open", false, "only report repos with open Dependabot PRs")
	c.Flags().BoolVar(&postReview, "post-review", false, "with --apply, post each agent verdict as a PR comment (off by default)")
	c.Flags().IntVar(&maxReviews, "max-reviews", 10, "most agent reviews in one run (0 for no limit)")
	c.Flags().IntVar(&parallel, "parallel", runner.DefaultParallel, "most repositories processed at once")
	c.Flags().IntVar(&reviewPar, "review-parallel", runner.DefaultReviewParallel, "most agent reviews run at once")
	completeSelection(c)
	return c
}

func withRepoSelection(command string, repos, owners []string, includeSkipped bool) string {
	args := []string{command}
	for _, repo := range repos {
		args = append(args, "--repo", shellQuote(repo))
	}
	for _, owner := range owners {
		args = append(args, "--owner", shellQuote(owner))
	}
	if includeSkipped {
		args = append(args, "--include-skipped")
	}
	return strings.Join(args, " ")
}

// checkSelection trims the names given to --repo and --owner in place and
// rejects empty ones, and owners written owner/name, as usage errors.
func checkSelection(cmd *cobra.Command, repos, owners []string) error {
	// An empty --repo, as an unset variable in a script gives, must not
	// mean every repo, as no --repo at all does.
	if cmd.Flags().Changed("repo") {
		if len(repos) == 0 {
			return usageError{errors.New("--repo needs a repo name")}
		}
		if gaveEmpty(cmd, "repo") {
			return usageError{errors.New("--repo has an empty repo name")}
		}
		for i := range repos {
			if repos[i] = strings.TrimSpace(repos[i]); repos[i] == "" {
				return usageError{errors.New("--repo has an empty repo name")}
			}
		}
	}
	if cmd.Flags().Changed("owner") {
		if len(owners) == 0 {
			return usageError{errors.New("--owner needs an owner name")}
		}
		if gaveEmpty(cmd, "owner") {
			return usageError{errors.New("--owner has an empty owner name")}
		}
		for i := range owners {
			switch owners[i] = strings.TrimSpace(owners[i]); {
			case owners[i] == "":
				return usageError{errors.New("--owner has an empty owner name")}
			case strings.Contains(owners[i], "/"):
				return usageError{fmt.Errorf("--owner takes an owner, not %q; use --repo for one repo", owners[i])}
			}
		}
	}
	return nil
}

// emptyName is a --repo or --owner flag that remembers being given an
// empty value: pflag's string slice drops one given beside others, as in
// -r "" -r a, which would then mean the other repos alone.
type emptyName struct {
	pflag.Value
	given bool
}

func (e *emptyName) Set(s string) error {
	e.given = e.given || strings.TrimSpace(s) == ""
	return e.Value.Set(s)
}

// keepEmpty has c's flags of these names remember an empty value, for
// checkSelection to reject.
func keepEmpty(c *cobra.Command, names ...string) {
	for _, name := range names {
		f := c.Flags().Lookup(name)
		f.Value = &emptyName{Value: f.Value}
		// Help would otherwise show "(default [])", not knowing the type.
		f.DefValue = ""
	}
}

func gaveEmpty(cmd *cobra.Command, name string) bool {
	e, ok := cmd.Flags().Lookup(name).Value.(*emptyName)
	return ok && e.given
}

// newAgent builds the agent named by --agent, or the configured one; the
// demo build replaces it.
var newAgent = func(cfg config.Agent, name string) (review.Agent, error) {
	if name == "" {
		name = cfg.Use
	}
	var agent review.Agent
	switch strings.ToLower(name) {
	case "claude":
		agent = review.Claude{Model: cfg.Claude.Model, ConfigDir: cfg.Claude.ConfigDir, MaxBudgetUSD: cfg.Claude.MaxBudgetUSD}
	case "codex":
		agent = review.Codex{Model: cfg.Codex.Model, Home: cfg.Codex.Home}
	case "api":
		return newAPIAgent(cfg.API)
	default:
		return nil, fmt.Errorf("unknown agent %q (want %s)", name, config.AgentList())
	}
	if _, err := exec.LookPath(agent.Name()); err != nil {
		return nil, fmt.Errorf("%s is not installed or not on PATH", agent.Name())
	}
	return agent, nil
}

// newAPIAgent builds the api agent, reading its key from the variable
// key_env names. It runs no program, so nothing is looked up on PATH.
func newAPIAgent(cfg config.API) (review.Agent, error) {
	if cfg.URL == "" || cfg.Model == "" {
		return nil, errors.New("the api agent needs api.url and api.model in the config")
	}
	key := ""
	if cfg.KeyEnv != "" {
		if key = os.Getenv(cfg.KeyEnv); key == "" {
			return nil, fmt.Errorf("api.key_env names %s, which is not set", cfg.KeyEnv)
		}
	}
	return review.API{URL: cfg.URL, Model: cfg.Model, Key: key, Tools: cfg.UsesTools(), MaxTurns: cfg.MaxTurns}, nil
}

// newClient builds the GitHub client; tests and the demo build replace it.
var newClient = github.New

// setupReviews gives r an agent reviewer with its checkouts and verdict
// cache in the XDG cache and state directories. It holds locks until
// release is called, so a second review run cannot share the checkouts,
// and removes the checkouts of repositories not in the config that no
// review used for 30 days. A checkout it cannot remove is a warning of
// the run's, not a reason to skip the reviews.
func setupReviews(r *runner.Runner, cfg *config.Config, agent review.Agent, client github.Client, maxReviews int) (release func(), err error) {
	cacheDir, err := config.CacheDir()
	if err != nil {
		return nil, err
	}
	stateDir, err := config.StateDir()
	if err != nil {
		return nil, err
	}
	if release, err = review.Lock(filepath.Join(stateDir, "review.lock")); err != nil {
		return nil, err
	}
	// Checkouts live under the cache directory, which can be shared by
	// runs using different state directories. Keep the state lock too,
	// for compatibility with runs started by earlier versions.
	releaseCheckouts, err := review.Lock(filepath.Join(cacheDir, "checkouts.lock"))
	if err != nil {
		release()
		return nil, err
	}
	releaseState := release
	release = func() {
		releaseCheckouts()
		releaseState()
	}
	verdicts, err := review.OpenCache(verdictsPath(stateDir))
	if err != nil {
		release()
		return nil, err
	}
	token, _ := auth.TokenForHost("github.com")
	ws := &review.Workspace{Root: filepath.Join(cacheDir, "checkouts"), Token: token}
	keep := map[string]bool{}
	for _, rc := range cfg.Repos {
		keep[rc.FullName()] = true
	}
	if err := ws.Prune(keep); err != nil {
		r.Warn("prune checkouts: " + err.Error())
	}
	r.Reviewer = newReviewer(agent, client, ws, cfg.Agent.Timeout)
	r.AgentName, r.Verdicts, r.MaxReviews = agent.Name(), verdicts, maxReviews
	return release, nil
}

// newReviewer has agent review PRs in checkouts under ws; the demo build
// replaces it.
var newReviewer = func(agent review.Agent, client github.Client, ws *review.Workspace, timeout time.Duration) review.Reviewer {
	return &review.AgentReviewer{Agent: agent, Details: client, Workspace: ws, Timeout: timeout}
}

// verdictsPath is where agent verdicts are kept between runs.
func verdictsPath(stateDir string) string { return filepath.Join(stateDir, "verdicts.json") }

var errInterrupted = errors.New("interrupted")

// completeSelection completes --repo and --owner from the config, so a
// shell can offer the configured repositories and their owners.
func completeSelection(c *cobra.Command) {
	_ = c.RegisterFlagCompletionFunc("repo", completeFromConfig(func(r config.Repo) string { return r.FullName() }))
	_ = c.RegisterFlagCompletionFunc("owner", completeFromConfig(func(r config.Repo) string { return r.Owner }))
}

// completeFromConfig completes with what name gives for each configured
// repository, each once and in config order.
func completeFromConfig(name func(config.Repo) string) cobra.CompletionFunc {
	return func(*cobra.Command, []string, string) ([]cobra.Completion, cobra.ShellCompDirective) {
		cfg, err := loadConfig()
		if err != nil {
			return nil, cobra.ShellCompDirectiveError
		}
		var out []cobra.Completion
		for _, r := range cfg.Repos {
			if n := name(r); !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}
