package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/cli/go-gh/v2/pkg/auth"
	"github.com/sglavoie/deps-handler/pkg/config"
	"github.com/sglavoie/deps-handler/pkg/github"
	"github.com/sglavoie/deps-handler/pkg/pr"
	"github.com/sglavoie/deps-handler/pkg/report"
	"github.com/sglavoie/deps-handler/pkg/review"
	"github.com/spf13/cobra"
)

var prCommandsAvailable = true
var prExtraCommandsAvailable = true

const demoPRUnavailable = "this command is unavailable in the demo build; try pr list, pr merge or pr handle"

var newPRClient = github.NewPRClient
var newPRWorkspace = func(root string) pr.Workspace {
	token, _ := auth.TokenForHost("github.com")
	return &review.Workspace{Root: root, Token: token}
}
var newLocalPRWorkspace = func(ctx context.Context, directory string) (pr.Workspace, func(), error) {
	token, _ := auth.TokenForHost("github.com")
	workspace, err := review.NewLocalWorkspace(ctx, directory, token)
	if err != nil {
		return nil, nil, err
	}
	return workspace, workspace.Close, nil
}
var newTaskAgent = func(cfg config.Agent, name string) (review.TaskAgent, error) {
	a, err := newAgent(cfg, name)
	if err != nil {
		return nil, err
	}
	task, ok := a.(review.TaskAgent)
	if !ok {
		return nil, errors.New("agent does not support PR tasks")
	}
	return task, nil
}

func newPRCmd() *cobra.Command {
	c := &cobra.Command{
		Use: "pr", Short: "List, review, repair and merge PRs, diagnose failures or rerun CI", Args: cobra.NoArgs,
		Example: `  deps-handler pr list
  deps-handler pr diagnose acme/Storefront#123 --list > repair.md`,
	}
	c.AddCommand(newPRListCmd(), newPRMergeCmd(), newPRHandleCmd(), newPRTaskCmd(false), newPRTaskCmd(true), newPRRerunCmd(), newPREvalCmd())
	return c
}

func newPRTaskCmd(fix bool) *cobra.Command {
	var output *outputFormat
	var agentName, focus, planPath, workingDirectory string
	var push bool
	var attempts int
	var waitTimeout time.Duration
	verb, short := "diagnose", "Explain merge blockers and produce a reusable AI repair handoff"
	if fix {
		verb, short = "fix", "Prepare an AI repair locally; --push publishes and verifies CI"
	}
	example := `  deps-handler pr diagnose acme/Storefront#123 --list > repair.md
  deps-handler pr diagnose acme/Storefront#123 --focus 'Linux build failure'
  deps-handler pr diagnose acme/Storefront#123 --json`
	if fix {
		example = `  deps-handler pr fix --plan repair.md --agent codex
  deps-handler pr fix acme/Storefront#123 --agent codex
  deps-handler pr fix acme/Storefront#123 --agent codex --push`
	}
	targetArgs := cobra.ExactArgs(1)
	use := verb + " <owner/repo#number | PR-URL>"
	if fix {
		targetArgs = cobra.MaximumNArgs(1)
		use = verb + " [owner/repo#number | PR-URL]"
	}
	c := &cobra.Command{
		Use: use, Short: short,
		Long:    prTaskHelp(fix),
		Example: example,
		Args:    targetArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			format, formatErr := output.resolve(cmd)
			if formatErr != nil {
				return formatErr
			}
			var plan *pr.RepairPlan
			if fix && cmd.Flags().Changed("plan") {
				if strings.TrimSpace(planPath) == "" {
					return usageError{errors.New("--plan needs a Markdown file path")}
				}
				var err error
				plan, err = pr.LoadPlan(planPath)
				if err != nil {
					return err
				}
			}
			var target github.PRTarget
			if len(args) == 1 {
				var err error
				target, err = github.ParsePRTarget(args[0])
				if err != nil {
					return usageError{err}
				}
			} else if plan != nil && plan.Target.Number > 0 {
				target = plan.Target
			} else {
				return usageError{errors.New("provide a PR target or --plan with PR metadata from pr diagnose")}
			}
			if plan != nil {
				if err := plan.ValidateTarget(target); err != nil {
					return usageError{err}
				}
			}
			if cmd.Flags().Changed("working-directory") && strings.TrimSpace(workingDirectory) == "" {
				return usageError{errors.New("--working-directory needs a directory path")}
			}
			if cmd.Flags().Changed("agent") && strings.TrimSpace(agentName) == "" {
				return usageError{errors.New("--agent needs an agent name")}
			}
			name := strings.ToLower(agentName)
			if name != "" && !config.ValidAgent(name) {
				return usageError{fmt.Errorf("unknown agent %q (want %s)", agentName, config.AgentList())}
			}
			if fix && (attempts < 1 || waitTimeout <= 0) {
				return usageError{errors.New("--max-attempts and --wait-timeout must be positive")}
			}
			cfg, err := loadPRConfig()
			if err != nil {
				return err
			}
			if name == "" {
				name = cfg.Use
			}
			if fix && name == "api" {
				return usageError{errors.New("pr fix needs --agent claude or --agent codex; api supports pr diagnose only")}
			}
			// The demo build must remain unable to reach real repositories.
			if !prCommandsAvailable || !prExtraCommandsAvailable {
				return errors.New(demoPRUnavailable)
			}
			agent, err := newTaskAgent(cfg, name)
			if err != nil {
				return err
			}
			client, err := newPRClient()
			if err != nil {
				return err
			}
			verdicts, err := openVerdicts(cmd)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
			defer stop()
			status := report.NewStatus(ctx, cmd.ErrOrStderr())
			defer status.Close()
			status.Set("reading " + target.String())
			context.AfterFunc(ctx, stop)
			var workspace pr.Workspace
			root := ""
			local := workingDirectory != ""
			keep := local
			if local {
				var release func()
				workspace, release, err = newLocalPRWorkspace(ctx, workingDirectory)
				if err != nil {
					return err
				}
				defer release()
			} else {
				root, err = os.MkdirTemp("", "deps-handler-pr-")
				if err != nil {
					return err
				}
				workspace = newPRWorkspace(filepath.Join(root, "checkout"))
			}
			defer func() {
				if root != "" && !keep {
					_ = os.RemoveAll(root)
				}
			}()
			service := &pr.Service{Client: client, Agent: agent, Plan: plan, Workspace: workspace,
				AgentTimeout: cfg.Timeout, WaitTimeout: waitTimeout, PollInterval: 10 * time.Second, MaxAttempts: attempts, Push: push,
				Progress: func(message string) { status.Progress(review.Clean(message)) },
				Verdicts: verdicts.Entries(),
			}
			var result pr.Result
			if fix {
				result, err = service.Fix(ctx, target, focus)
			} else {
				result, err = service.Diagnose(ctx, target, focus)
			}
			status.Close()
			if err != nil {
				result.Error = review.Clean(err.Error())
			}
			keep = local || (fix && (result.Prepared || err != nil) && result.Workspace != "")
			if result.Prepared {
				result.PublishCommand = fmt.Sprintf("deps-handler pr fix %s --push --working-directory %s --agent %s", target, shellQuote(result.Workspace), name)
				if configPath != "" {
					result.PublishCommand += " --config " + shellQuote(configPath)
				}
				if plan != nil {
					result.PublishCommand += " --plan " + shellQuote(plan.Source)
				}
			}
			if !keep {
				result.Workspace = ""
			} else if result.Workspace != "" {
				fmt.Fprintln(cmd.ErrOrStderr(), "Repair checkout kept at", result.Workspace)
			}
			if format == "json" {
				data, marshalErr := json.MarshalIndent(result, "", "  ")
				if marshalErr != nil {
					return marshalErr
				}
				if _, writeErr := fmt.Fprintln(cmd.OutOrStdout(), review.Clean(string(data))); writeErr != nil {
					return writeErr
				}
			} else if result.Snapshot.HeadOID != "" {
				render := pr.Table
				if format == "list" {
					render = pr.Markdown
				}
				if writeErr := render(cmd.OutOrStdout(), result); writeErr != nil {
					return writeErr
				}
			}
			if ctx.Err() != nil {
				return errInterrupted
			}
			if err != nil {
				return errors.New(review.Clean(err.Error()))
			}
			return nil
		},
	}
	c.Flags().StringVar(&agentName, "agent", "", "agent: "+config.AgentList()+" (default from config, otherwise claude)")
	c.Flags().StringVar(&focus, "focus", "", "failure or area to investigate")
	output = addOutputFlags(c, false)
	if fix {
		c.Flags().BoolVar(&push, "push", false, "push repair commits to the PR branch and verify GitHub CI")
		c.Flags().StringVar(&workingDirectory, "working-directory", "", "edit a clean checkout at or ahead of the PR head; include local commits and preserve dependencies")
		_ = c.MarkFlagDirname("working-directory")
		c.Flags().StringVar(&planPath, "plan", "", "follow a saved Markdown repair plan (infer PR from diagnose report when omitted)")
		_ = c.MarkFlagFilename("plan", "md", "markdown")
		c.Flags().IntVar(&attempts, "max-attempts", 3, "maximum edit/push/CI attempts with --push (local preparation runs once)")
		c.Flags().DurationVar(&waitTimeout, "wait-timeout", 15*time.Minute, "maximum wait for CI per commit")
	}
	return c
}

func loadPRConfig() (config.Agent, error) {
	path := configPath
	if path == "" {
		var err error
		path, err = config.DefaultPath()
		if err != nil {
			return config.Agent{}, err
		}
	}
	cfg, err := config.LoadForPR(path)
	if configPath == "" && errors.Is(err, os.ErrNotExist) {
		return config.Agent{Use: config.Agents[0], Timeout: config.DefaultAgentTimeout}, nil
	}
	if err != nil {
		return config.Agent{}, err
	}
	return cfg.Agent, nil
}

func prTaskHelp(fix bool) string {
	common := `
Accepts a github.com PR URL or owner/repo#number, for any PR author.
Agent settings come from your config when present; a configured repository
or config file is not required. Without a config, Claude is the default.
--agent overrides that choice. --focus selects a failure or area to examine.
Tables are the default; --list prints the original Markdown handoff and
--json prints a structured report. Invalid arguments exit 2; interrupts exit 130.`
	if fix {
		return `Repair the selected PR in a private checkout by default. Without --push,
edit files, run local validation and commit once locally. The checkout is
kept for inspection, with a diff summary and a command to continue with --push.
Local preparation does not confirm passing GitHub CI.

Use --push to publish repair commits to the PR head branch, wait for CI and
retry failures up to --max-attempts. Both modes check for concurrent updates
and wait for pending checks before editing. --wait-timeout bounds each CI wait.
Each attempt assesses repairability with a read-only task before editing.
If only reruns, human actions or more evidence are needed, it reports those
actions and exits 1 without starting an editing task or committing/pushing
on that attempt. Mixed cases repair supported code issues and retain the
other recommendations. CI reruns and external actions are never automatic.

Use --plan repair.md to implement a saved diagnosis or edited repair handoff.
The PR can be omitted when the file contains metadata from pr diagnose. An
explicit PR must match the report. The saved steps guide the repair; stale
plans and later retries get fresh evidence to adapt to current code.

Use --working-directory /path/to/repo to edit an existing local checkout.
It must be clean, on a non-base branch or detached HEAD, at the PR head or
containing local commits on top of it. Existing commits are preserved and
included in the repair, even if the agent needs no further file edits. With
--push, remote CI is checked again after publication. Diverged histories need
reconciliation; commits on the base branch must first be merged/rebased onto
the PR branch.
The command never resets or cleans the checkout. Ignored dependencies are
reused, and the directory is kept on every outcome.

A cached agent verdict rejecting the PR's current head ("verdicts") is
handed to the agent as evidence, and makes passing checks no reason to stop:
the agent verifies its concerns and repairs the confirmed ones.

Requires Claude or Codex. It never merges the PR; reviews and other manual
merge gates remain in the report. A failed repair keeps its checkout for
recovery. Exit 0 means a local repair was prepared or no repair was needed;
with --push it confirms passing CI with code merge conflicts resolved.
Exit 1 means preparation, repair or CI confirmation failed.
` + common
	}
	return `Read the selected PR and produce a concrete AI repair handoff. The report
includes current checks, merge blockers, failure evidence, proposed edits
and validation commands. It compares matching CI jobs at the recorded base
commit, with bounded base failure logs and explicit evidence gaps. It works
for passing, failing or pending CI. Each failure gets a recommended action:
code repair, rerun candidate, human action or insufficient evidence, with
supporting reasons and concrete next steps. JSON includes these under
analysis.recommendations. Reruns and external actions are suggestions only.

Use --list to save or paste the Markdown handoff into a coding session. The checkout
is read-only to the agent and nothing is pushed. Supports Claude, Codex or
the API agent. When a code repair is supported, the report includes a pr fix --plan
command to run after saving and reviewing the Markdown report. JSON exposes
the same command as repair_command. A completed report exits 0 even when it
finds blockers; an operational failure exits 1.
` + common
}
