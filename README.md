# deps-handler

[![CI](https://github.com/sglavoie/deps-handler/actions/workflows/ci.yml/badge.svg)](https://github.com/sglavoie/deps-handler/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/sglavoie/deps-handler)](https://github.com/sglavoie/deps-handler/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

deps-handler manages Dependabot updates across your repositories using your
`gh` login. Preview safe updates, merge them with `--apply`, and ask an AI
agent to review bigger bumps. It also lists, diagnoses, repairs and merges
explicitly selected pull requests from any author.

![deps-handler showing status, reviewing Dependabot updates and repairing a fictional pull request](docs/demo.gif)

```bash
deps-handler init --discover     # find your repos that use Dependabot
deps-handler status             # see what is ready and what needs attention
deps-handler dependabot --apply  # merge safe updates
```

`status` shows one line per repository with open Dependabot PRs, totals for
would merge / waiting / held / failing, and a next command. It makes read-only
GitHub requests without agent reviews; `status --json` uses the same schema as
`dependabot --open --json`. Run `dependabot` for the full dry run.

To check whether one upgrade fails in several repositories before merging a
batch, group the same PRs by the update they propose, then drill into one
package:

```text
$ dh status --by-package
PACKAGE           ECOSYSTEM      UPDATE         REPOS  PRS  WOULD MERGE  WAITING  HELD  FAILING
typescript        npm            5.7.2 → 5.8.0  4      4    1            0        1     2 in 2 repos
actions/checkout  githubactions  4.2.1 → 4.2.2  3      3    3            0        0     0

failing in 2 repos: npm:typescript 5.7.2 → 5.8.0
next: dh status --package npm:typescript

$ dh status --package typescript
typescript (npm)  5.7.2 → 5.8.0  ·  4 PRs in 4 repos
  acme/api#42     failing      typecheck, test
  acme/web#81     failing      typecheck
  acme/admin#17   held         minor update exceeds limit (patch)
  acme/worker#23  would merge
  shared failing check in 2 repos: typecheck

a shared check name is a clue, not a cause; diagnose one: dh pr diagnose acme/api#42
```

Both views are read-only text, keep `--owner`, and refuse `--json`; see
[behaviour](docs/behaviour.md#status-by-package) for how updates are matched.

To pause that release everywhere while you investigate, hold it. Its PRs are
skipped by `status`, dry runs and `--apply`, in every repository and from any
starting version, grouped PRs included, while other updates keep merging:

```text
$ dh hold npm:typescript@5.8.0 --for 7d --reason "Breaks typechecking"
held npm:typescript@5.8.0 until 2026-12-21 09:00: Breaks typechecking

$ dh status --package npm:typescript
typescript (npm)  5.7.2 → 5.8.0  ·  4 PRs in 4 repos
  acme/api#42     failing  typecheck, test
  acme/web#81     failing  typecheck
  acme/admin#17   held     minor update exceeds limit (patch)
  acme/worker#23  held     on hold: npm:typescript@5.8.0 until 2026-12-21 09:00 (Breaks typechecking)
  shared failing check in 2 repos: typecheck

$ dh unhold npm:typescript@5.8.0
lifted hold on npm:typescript@5.8.0
```

Holds expire on their own, are local to the machine's state directory, and
are ignored by the GitHub App and `pr merge`; see
[dependency holds](docs/behaviour.md#dependency-holds).

Once you're happy with the release, preview and merge it alone. Only PRs whose
every update is that exact release are touched; the others get no review,
comment, rebase or merge, and holds still apply:

```text
$ dh dependabot --package npm:typescript@5.8.0
$ dh dependabot --package npm:typescript@5.8.0 --apply
```

To try it in one repository first, add `--canary`: that repository merges
first, and the others wait until CI passes on the commit it landed:

```text
$ dh dependabot --package npm:typescript@5.8.0 --canary acme/api
$ dh dependabot --package npm:typescript@5.8.0 --canary acme/api --apply
```

See [targeted merges](docs/behaviour.md#targeted-merges) and
[canary rollouts](docs/behaviour.md#canary-rollouts).

Bare `dh` or `deps-handler` prints help, with a pointer to `status` on a terminal.
It makes no network requests and needs no config. Piped bare output and explicit
`--help` / `help` print help without the pointer. After `init --discover` writes
the config, it lists the repositories found (up to 20 names) and suggests
`status` for the compact overview and `dependabot` for the full dry run;
`--stdout` still prints only the config.

The `pr` commands [list and merge PRs](#list-open-prs),
[review non-Dependabot PRs](#review-repair-and-merge-non-dependabot-prs),
and [diagnose or repair a selected PR](#diagnose-or-repair-a-specific-pr).

The free [GitHub App](docs/app/README.md) reports into a Dependency health
issue and merges only in repositories that opt in.

<sub>The demo uses fictional repositories. [Try it without your repositories](#try-it-without-your-repositories).</sub>

## Install

```bash
brew install --cask sglavoie/tap/deps-handler           # macOS, Linux
go install github.com/sglavoie/deps-handler@latest      # Go 1.27+
```

Or download a binary from the [releases](https://github.com/sglavoie/deps-handler/releases).

Homebrew and `just install` also install `dh` as a short alias for
`deps-handler`, with the same commands and flags (for example,
`dh dependabot --apply` or `dh pr diagnose acme/Storefront#123`).
For Go or manual installs, add `alias dh=deps-handler` to your shell's
startup file (`~/.zshrc` or `~/.bashrc`; fish: `alias --save dh deps-handler`).

deps-handler needs [`gh`](https://cli.github.com) logged in (`gh auth login`)
or `GH_TOKEN` set. Agent review also needs
[Claude Code](https://docs.claude.com/en/docs/claude-code) or
[Codex](https://github.com/openai/codex) on `PATH`, on Linux or macOS.

Only github.com is supported. If `GH_HOST` or your sole `gh` login selects
another host, runs and repository discovery stop before making requests:
review checkouts and cached verdicts assume github.com. Set
`GH_HOST=github.com` to select your github.com account explicitly.

The Homebrew cask installs shell completions for bash, zsh and fish,
which complete `-r` and `--owner` with your configured repos. Otherwise,
load `deps-handler completion bash` (or `zsh`, `fish`, `powershell`);
`deps-handler completion --help` says how.

### Upgrading from deps-merger

The command is now `deps-handler`. Stop existing runs before switching,
and update scripts, scheduled jobs and shell completion setup to use it.
Move the `deps-merger` directories under your XDG config, state and cache
roots to `deps-handler` (by default `~/.config`, `~/.local/state` and
`~/.cache`). This preserves your config, cached verdicts and checkouts.
An explicit `--config` path still works without moving that file.
Rename repository policy files from `.github/deps-merger.yml` to
`.github/deps-handler.yml`, and owner policy files from `deps-merger.yml`
to `deps-handler.yml` in the owner's `.github` repository.

Hosted deployments also use `deps-handler-cloud` directories and systemd
service names. Stop the old services before moving their config and state,
and update paths in environment files and tunnel configuration before
installing and starting the renamed services. The `DMC_*` environment
variables, database format and `dmc` service account keep their existing
names. Existing Dependency health issues are recognized and updated.

## Usage

Use `status` for a compact overview and `dependabot` for Dependabot PRs across
configured repositories. Use `pr list`, `pr merge` and `pr handle` for general
PR work, or `pr diagnose`, `pr fix` and `pr rerun` for a selected PR. Update scripts
and scheduled jobs that used `run` to use `dependabot` with the same flags.

```bash
deps-handler init                         # write an example config, then list your repos in it
deps-handler init --discover              # or fill it with your repos that use Dependabot
deps-handler status                       # compact, read-only Dependabot overview (--owner)
deps-handler status --by-package          # the same PRs grouped by proposed update
deps-handler status --package typescript  # each PR updating one package, with failing checks
deps-handler repos                        # effective policy per repo (--json, -r, --owner)
deps-handler drift                        # packages your repos use at different versions
deps-handler drift --package react        # where one package stands in each repo
deps-handler drift --package react --explain  # why each repo is behind on it
deps-handler coverage                     # projects Dependabot's config misses
deps-handler dependabot                   # dry run: report only
deps-handler dependabot --apply           # merge safe PRs
deps-handler dependabot --open            # only repos with open Dependabot PRs
deps-handler dependabot -r Storefront --json  # one repo, machine-readable
deps-handler dependabot --markdown        # GitHub Markdown, as for an issue body
deps-handler dependabot --review --apply  # let an AI agent judge bigger updates too
deps-handler pr list                       # open PRs across accessible repos
deps-handler pr list --owner acme --repo Storefront --repo API --json
deps-handler pr merge --owner acme --repo Storefront --repo API  # preview eligible merges
deps-handler pr merge acme/Storefront#123 --apply  # merge a PR from any author
deps-handler pr handle acme/Storefront#123 --agent claude  # review any non-Dependabot PR
deps-handler pr handle --repo acme/Storefront --agent claude --apply  # review, repair and merge
deps-handler pr diagnose acme/Storefront#123 --list > repair.md  # AI repair handoff
deps-handler pr rerun acme/Storefront#123           # preview failed Actions jobs
deps-handler pr rerun acme/Storefront#123 --apply   # rerun once and watch new attempts
deps-handler pr fix acme/Storefront#123 --agent codex    # edit and commit locally for review
deps-handler pr fix acme/Storefront#123 --agent codex --push  # publish and verify CI
deps-handler verdicts              # the agent's cached verdicts
deps-handler verdicts acme/Storefront --json  # one repo's, with concerns
deps-handler hold npm:typescript@5.8.0 --for 7d --reason "Breaks typechecking"  # pause one release
deps-handler holds                 # active holds, with reason and expiry
deps-handler unhold npm:typescript@5.8.0  # lift a hold now
deps-handler dependabot --package npm:typescript@5.8.0 --apply  # merge one release only
```

Configured repository and owner filters suggest a nearby name when you make
a typo, for example `-r storefrnt` suggests `storefront`. The command still
exits 2; it never selects the suggestion automatically.

### Spot version drift across repositories

`dh drift` compares the dependencies of your configured repositories and
lists the packages they use at different versions, widest drift first:

```text
╭────────────────────────────────┬───────┬────────┬────────┬───────────────────────────────────╮
│ PACKAGE                        │ DRIFT │ NEWEST │ BEHIND │ VERSIONS                          │
├────────────────────────────────┼───────┼────────┼────────┼───────────────────────────────────┤
│ react npm                      │ major │ 19.0.0 │ 2 of 3 │ 19.0.0 ×1 · 18.3.1 ×1 · 17.0.2 ×1 │
│ actions/checkout githubactions │ major │ 4.*.*  │ 1 of 5 │ 4.*.* ×4 · 3.*.* ×1               │
│ typescript npm                 │ minor │ 5.7.2  │ 2 of 3 │ 5.7.2 ×1 · 5.6.3 ×2               │
╰────────────────────────────────┴───────┴────────┴────────┴───────────────────────────────────╯
```

It shows where Dependabot is quiet: a pinned range, an `ignore` or a
missing ecosystem leaves a repository behind without a PR to say so.
`--package react` (or `npm:react`, `go:golang.org/x/net`) lists the version
each repository uses, `--ecosystem npm` narrows to one ecosystem, `--all`
adds the packages that are already aligned, and `--repo` / `--owner` select
repositories as `dependabot` does. Table, `--list` (one line per package
version) and `--json` output are available.

Dependencies come from GitHub's dependency graph, exported as an SBOM for
each repository's default branch, so nothing is checked out. The dependency
graph must be enabled (it is by default for public repositories). Only
direct dependencies are compared unless you pass `--transitive`, and
platform builds such as `@esbuild/linux-x64` are left out with them, since
they move with the package that installs them. Actions pinned to commits
cannot be ordered: they are shown but never counted as newest or behind.
GitHub generates at most 100 SBOMs an hour, so each is cached for six hours;
`--refresh` generates them again. A repository that cannot be read is
reported and makes the command exit 1, after the others are compared.

`--explain` says why each repository is behind, so you know where to look:

```text
$ dh drift --package npm:react --explain
react (npm) · newest 19.0.0 · major drift
╭────────────────┬─────────┬──────────────────────────────────────────────────────────────╮
│ REPOSITORY     │ VERSION │ REASON                                                       │
├────────────────┼─────────┼──────────────────────────────────────────────────────────────┤
│ acme/web       │ 19.0.0  │ Newest among selected repos                                  │
│ acme/admin     │ 18.3.1  │ Major updates ignored for react in .github/dependabot.yml    │
│ acme/api       │ 18.3.1  │ PR #142 to 19.0.0 open 12 days, typecheck failing for 3 days │
│ acme/tools     │ 18.3.1  │ Unknown — covered by updates[0] for /, no matching open PR   │
│ acme/dashboard │ 18.2.0  │ Version updates disabled for /apps/dashboard (updates[0])    │
│ acme/docs      │ 17.0.2  │ No matching Dependabot rule for /docs                        │
╰────────────────┴─────────┴──────────────────────────────────────────────────────────────╯

5 repos behind explained: 1 open PR · 1 ignored · 1 disabled · 1 no rule · 1 unknown
1 package drifts across 6 repos
dependency graphs: 6 read from GitHub
```

An open Dependabot PR to a newer version comes first, with its age and
checks (how long a check has been failing is told apart from how long the
PR has been open). Without one, the reason comes from the repository's
Dependabot config: no config, no rule for the package's project, updates
disabled with `open-pull-requests-limit: 0`, or an `ignore` or `allow` list
that rules the jump out. In a monorepo, the manifests (`package.json`,
`go.mod`) tell which project uses the package, so an unrelated uncovered
app is not blamed. When the evidence does not settle it, the reason says
`Unknown` and what is known. Without `--package`, one table lists the
repositories behind across every package `drift` selects. `--list` gives
one line per package and repository with a `KIND`, and `--json` adds
`explanations` to each package. Without `--explain`, `drift` reads nothing
but the dependency graphs.

### Find projects Dependabot misses

A new app in a monorepo can slip past both `status` and `drift` if nobody
adds it to `.github/dependabot.yml`. `dh coverage` audits the default branch
of each configured repository: it finds the npm, Go module, Docker and
GitHub Actions projects, checks each against the config's version-update
rules, and prints copyable YAML for the gaps.

```text
$ dh coverage --repo storefront --repo billing --repo docs
╭─────────────────┬────────────────┬─────────────┬───────────┬───────────────────────────────────────────────────────────────╮
│ REPOSITORY      │ ECOSYSTEM      │ DIRECTORY   │ COVERAGE  │ NOTE                                                          │
├─────────────────┼────────────────┼─────────────┼───────────┼───────────────────────────────────────────────────────────────┤
│ acme/storefront │ npm            │ /           │ Covered   │ with 1 workspace member                                       │
│ acme/storefront │ npm            │ /apps/admin │ Missing   │                                                               │
│ acme/storefront │ github-actions │ /           │ Missing   │                                                               │
│ acme/billing    │ docker         │ /           │ Uncertain │ updates[1] checks branch release, not the default branch main │
│ acme/billing    │ npm            │ /           │ Covered   │                                                               │
│ acme/billing    │ github-actions │ /           │ Covered   │                                                               │
│ acme/docs       │ npm            │ /           │ Disabled  │ updates[0] sets open-pull-requests-limit: 0                   │
│ acme/docs       │ github-actions │ /           │ Covered   │                                                               │
╰─────────────────┴────────────────┴─────────────┴───────────┴───────────────────────────────────────────────────────────────╯

acme/storefront: add under updates: in .github/dependabot.yml

  - package-ecosystem: npm
    directory: /apps/admin
    schedule:
      interval: weekly
  - package-ecosystem: github-actions
    directory: /
    schedule:
      interval: weekly

4 of 8 projects covered across 3 repos · 2 missing · 1 uncertain · 1 disabled
coverage means a version-update rule applies, not that a PR will be opened
```

A workspace member the root's `workspaces` (or `pnpm-workspace.yaml`) claims
is carried by the root's rule; a `package.json` no workspace claims is an
independent project that needs its own. `directories` patterns are matched
as Dependabot matches them. A repository without a config gets a complete
starter file. Only confirmed gaps (`Missing`) get YAML; `Uncertain` rows say
what evidence is missing. Coverage means a rule applies, not that a PR will
be opened or that dependencies are current. Nothing is written: editing the
config and opening the PR are left to you. `--repo` / `--owner` select
repositories as `drift` does, and `--list` and `--json` are available. A
repository that cannot be read, or whose config cannot be parsed, is
reported apart from the gaps and makes the command exit 1, after the others
are audited; gaps alone exit 0.

### List open PRs

`dh pr list` lists open PRs in every repository available to your GitHub
account, including drafts and Dependabot PRs. It does not need a config file.
Use one `--owner` to narrow to an owner, and repeat `--repo` to select multiple
repositories. `--repo owner/name` works without `--owner`; `--repo name` selects
matching repository names across owners, or that owner's repository when
`--owner` is set. The filters combine, and `--json` emits structured results.
Repositories are read up to 10 at a time; results stay oldest first and a
failed read stops the listing without partial output. The table links PR
references on a terminal and includes a URL column when redirected. `AGE`
shows elapsed time (`3d`, `5w`); drafts have a dim `draft` marker after the
title. `--list` retains its original date, draft and URL columns.

### Merge PRs from any author

`dh pr merge` previews eligible merges across accessible repositories, with
the same `--owner` and repeatable `--repo` / `-r` filters as `pr list`.
It accepts any PR author, including Dependabot and PRs repaired by someone
else. No project config, AI agent or local checkout is required.

```sh
dh pr merge --owner acme --repo Storefront --repo API
dh pr merge --owner acme --repo Storefront --repo API --apply
dh pr merge acme/Storefront#123 https://github.com/other/API/pull/42 --apply
dh pr merge 123 --owner acme --repo Storefront --apply --merge-method squash
dh pr merge --repo acme/Storefront --json
```

Explicit PR references and repository filters are separate selection modes.
PR numbers can be used with one `--repo owner/name`, or one bare `--repo`
and `--owner`. Without references or filters, all accessible repositories
are selected. Discovery completes before any writes; discovered PRs are
processed oldest first, with fresh state for each merge.
The merge table links PR references on a terminal and marks `would_merge`
and `merged` with ✓, and `skipped` with ·. Other statuses keep their labels;
`--list` and `--json` retain their original statuses.

Preview is the default; add `--apply` to merge. Drafts and closed PRs are
skipped. Merging requires write access, clean GitHub mergeability, satisfied
review requirements and passing checks. A confirmed empty check list is
allowed; pending, failed or incomplete checks block merging. The command
does not run an AI review, repair code, rerun CI or bypass branch protection.
Use `pr handle` below when you want code review and repair before merging.

The merge method defaults to squash, then merge or rebase if unavailable.
`--merge-method` requires that method to be enabled. Every merge pins the
current head SHA. An uncertain response is reconciled by reading GitHub's
PR state, never by automatically repeating the merge request.

Tables are the default; `--list` prints plain rows and `--json` emits an
array with each target, snapshot, outcome, blockers and merge attempt.
Blocked or errored PRs do not prevent processing the rest. A completed
preview exits 0 even with blockers; an operational error or an apply with
blocked PRs exits 1. Skipped PRs do not fail the run. Invalid arguments exit 2
and interruption exits 130.

### Review, repair and merge non-Dependabot PRs

`pr handle` is a separate workflow from `dependabot`. It always excludes PRs
originally opened by Dependabot, including explicitly named PRs and those
someone later repaired. PRs from other bots are eligible. It does not use the
Dependabot repository list or dependency update policy.

```bash
# Preview a code review and proposed actions for one or more selected PRs
dh pr handle acme/Storefront#123 acme/Storefront#125 --agent claude

# Authorize repairs, pushes, supported CI reruns and merging for those PRs
dh pr handle acme/Storefront#123 acme/Storefront#125 --agent claude --apply

# Preview every open PR in one explicitly named repository
dh pr handle --repo acme/Storefront --agent codex

# Handle that repository's PRs, requiring squash merges
dh pr handle --repo acme/Storefront --agent codex --apply --merge-method squash
```

Supply PR references (GitHub URLs also work) or `--repo owner/name`, exclusively.
Repository discovery completes before processing starts, oldest PR first.
Processing is serial and refreshes each PR against the current base, so a
preceding merge cannot leave the next review based on older code. New PRs
are not discovered during processing. Explicit PR references run in the order
given. Drafts, closed PRs and Dependabot PRs are reported as skipped.

The agent reviews the description, full change, relevant source and tests,
CI evidence and review discussions, even when CI is already green. Its verdict
is to approve, propose concrete repairs, or identify a blocker. Unclear intent
produces a specific question in the recommendations instead of speculative
changes. A preview only reads code and evidence; it does not execute tests or
publish anything. Agent execution can incur the selected provider's normal costs.

With `--apply`, supported repairs are made in a private checkout, validated and
pushed to the PR's head branch. The command waits for CI and reviews the new
head again before considering a merge. It can also rerun an identified GitHub
Actions job when the review cites evidence of a transient failure, at most once
per workflow per head. A repair whose local validation fails or cannot finish
stays in its checkout without a push. The command never reruns external or
unidentified checks. Repairs
and reruns share `--max-attempts` (3 by default), followed by a final review.
`--wait-timeout` defaults to 15 minutes per CI wait. A failed apply keeps its
checkout and reports its path for recovery; successful runs clean theirs up.

Approval is an internal AI verdict, not a GitHub approval. Merging requires
passing CI with at least one check that ran, complete check and discussion
evidence, resolved review discussions, write permission and GitHub reporting
the PR mergeable and clean with its review requirements satisfied. No required
approvals are fabricated, discussions resolved or branch rules bypassed.
The discussion read is bounded to 100 issue comments, reviews, review threads
and comments per thread; a larger or incomplete list blocks handling and is
reported. Code, base or discussion changes during review invalidate the result;
changes during editing keep the edits local without pushing them.

Merges pin the reviewed head SHA. A merge request with an uncertain response
is reconciled by reading the PR's state and is never automatically retried.
The default method prefers squash, then merge or rebase according to what the
repository allows; `--merge-method` requires the specified method instead.
The command does not post GitHub reviews or comments, mark drafts ready, or
perform account or service configuration changes.

Agent settings come from config when available; no config or configured
repository is required. Claude is the default. Claude and Codex support
`--apply`; the API agent supports preview only. `--json` returns an array of
per-PR results, including review history, repair validation, pushed heads,
reruns, merge attempts, blockers and retained checkout paths. `--list` prints
a Markdown report. Text reports include each PR's outcome and next actions.

A preview exits 0 when all reviews completed, even if they identified blockers.
With `--apply`, exit 0 means every eligible PR merged; skipped PRs do not fail
the run. An error or an eligible PR left blocked exits 1. Other selected PRs
are still processed. Invalid arguments exit 2 and interruption exits 130.

`pr fix --push` remains repair-only and accepts any PR author. A repaired
Dependabot PR can be merged with `pr merge --apply`: `dependabot` excludes
it under its authorship policy and `pr handle` excludes its original author.

### Diagnose or repair a specific PR

Point at any PR by URL or `owner/repo#number`, including PRs outside your
configured repositories and PRs opened by someone other than Dependabot:

```bash
# Get a plan to paste into your next coding session; nothing is pushed.
deps-handler pr diagnose https://github.com/acme/Storefront/pull/123 \
  --agent codex --list > repair.md

# Focus on a particular failure, or request structured output.
deps-handler pr diagnose acme/Storefront#123 --focus 'Linux build failure'
deps-handler pr diagnose acme/Storefront#123 --json

# Prepare a local repair from a saved report (edit its steps first if needed).
# The report identifies the PR, so no PR argument is needed.
deps-handler pr fix --plan repair.md --agent codex

# Or provide the PR explicitly alongside the saved plan.
deps-handler pr fix acme/Storefront#123 --plan repair.md --agent codex

# Reuse an existing PR checkout and its installed dependencies.
deps-handler pr fix --plan repair.md --agent codex \
  --working-directory /path/to/Storefront

# Publish a reviewed local repair and verify its GitHub CI.
# Use the checkout path printed by the preparation command.
deps-handler pr fix acme/Storefront#123 --agent codex --push \
  --working-directory /path/to/retained/checkout

# Or repair, push and verify CI directly, without an existing plan.
deps-handler pr fix acme/Storefront#123 --agent codex --push \
  --max-attempts 3 --wait-timeout 15m
```

`diagnose` reads the PR's current checks, merge state, description, diff and
available failed GitHub Actions job logs and annotations. It also reads checks
at the recorded base commit SHA and bounded failure logs for that commit.
Its Markdown handoff identifies the PR and commit, explains likely causes,
proposes concrete edits
and validation commands, and lists remaining work and evidence gaps. It also
works when checks pass, are pending, are missing, or only some fail. External
CI, expired logs and access failures are reported as evidence gaps.

For verified failed GitHub Actions jobs, diagnosis also collects bounded
workflow artifacts: Playwright `error-context.md`, JUnit XML and JSON test
reports, and text logs. The agent receives these excerpts even when job logs
are unavailable. Markdown and JSON (`artifact_evidence`) preserve the run,
attempt, commit, artifact ID and file path. Screenshots and trace archives are
listed with a download command for manual inspection; their contents are not
interpreted. Expired artifacts, missing permissions, earlier attempts and
collection limits remain explicit evidence gaps. Artifacts are read in memory
and never extracted or executed. Fresh repair attempts use the same evidence;
a matching saved plan reuses the excerpts already in its Markdown.

The base CI comparison matches jobs by app, workflow and name, preferring the
same event. It labels observed outcomes such as `both-failed` and
`base-passed-pr-failed`. A `push` baseline can be compared with a
`pull_request` job, but the report flags different triggers because their
inputs, permissions and conditions may differ. Matching failures do not prove
the same root cause, and a passing base job does not prove the update caused
the PR failure. Missing checks, incomplete lists (more than 100 contexts),
ambiguous runs and unknown producer identities remain explicit uncertainties.
Status contexts and external checks without workflow identity are uncomparable.
Markdown includes base check links and failure excerpts; JSON exposes the
same evidence and per-job outcomes under `base_comparison`, with producer IDs
and events on each check. The comparison records its own head SHA, so it still
identifies the evidence if a repair later publishes a new commit. Both
diagnosis and fresh repair attempts give this comparison to the agent before
it proposes or makes edits. A matching saved plan reuses the comparison in
its Markdown without downloading the evidence again.

Diagnosis gives each failure a structured recommended action: `code_repair`,
`rerun_candidate`, `human_action`, or `insufficient_evidence`, with supporting
evidence and a concrete next step. A job that never started because of billing
calls for an account fix; a suspected transient failure may call for a rerun.
Reruns and external changes are suggestions only and are never performed
automatically. Mixed failures keep separate actions for code and external blockers.
JSON exposes these under `analysis.recommendations`, with `subject`, `action`,
`reason` and `next_step` on each entry.

For a `rerun_candidate` with a uniquely named, verified GitHub Actions job,
diagnosis also prints an exact `pr rerun` preview command. JSON exposes these
as `rerun_commands`; identified checks include `job_id`, `run_id` and
`run_attempt`. Duplicate check names keep their recommendations but get no
automatic command, since a name alone cannot identify which job to rerun.

For a PR that meets the repair prerequisites, diagnosis includes a
`pr fix --plan repair.md` command only when at least one code repair is supported
and either checks are not confirmed passing or a base-branch repair is needed.
Save the Markdown report, review or edit its steps, and substitute
its saved path in that command. Claude and Codex diagnoses keep their agent
choice; API diagnoses suggest Codex for the repair. JSON reports expose the
same command as `repair_command` when available. The suggested command prepares
the repair locally; it does not push unless you add `--push`.

With `--plan repair.md`, the AI implements the saved diagnosis and any edits
you made to its steps and validation commands. It reads the file without
modifying it. The PR is inferred from the report header or `PR:` line; an
explicit PR must match. A custom Markdown plan without PR metadata requires
an explicit PR argument. The command still reads current PR/check state and
checks for concurrent updates. When the saved head and base match, it reuses
the existing diagnosis without downloading failure logs again on the first
attempt. If the code has changed, commit metadata is missing, or another attempt is needed, it
refreshes failure evidence and adapts the saved steps rather than generating
a new plan. Plans must be non-empty UTF-8 Markdown files of at most 1 MiB.

`--working-directory /path/to/repo` runs the repair agent directly in an
existing checkout, including a Git worktree. The directory must be the
repository root, with no staged, unstaged or untracked changes, on a non-base
branch or detached HEAD. It can be at the selected PR head or contain local
commits on top of it. Those commits are preserved and included in the repair.
If they already fix the issue, the AI validates them without creating an empty
commit. With `--push`, the command publishes them and verifies their CI.
The command never resets, cleans, switches branches or deletes this directory;
ignored dependencies such as `node_modules` are preserved. Successful repairs commit to its current branch (or detached HEAD)
and remain local unless `--push` publishes them to the selected PR branch.
An exclusive lock prevents two deps-handler repairs from sharing the checkout. Existing remote URLs are left unchanged.
Directory selection does not change the agent's network permissions or fix
registry/DNS failures.

The remote PR head is fetched into a private ref when needed to check ancestry.
Diverged history is rejected with instructions to merge, rebase or cherry-pick
your work onto the PR. Commits made on `main` belong to the base branch: check
out the PR branch and merge/rebase `main` into it before rerunning. The command
keeps the base branch protected. Passing or pending CI on the older remote
commit never skips unpublished local commits; the tool validates the local code.
With `--push`, it publishes that code and observes CI for the resulting head.

`fix` prepares a repair locally by default. It waits for pending CI and assesses
repairability with a read-only agent task before editing. When no code repair
is supported, it reports the recommended actions and exits 1 without starting
an editing task, committing or pushing on that attempt. Mixed cases address
supported code repairs and retain the other recommendations. Each attempt shares
its collected evidence between assessment and editing; logs are not downloaded
twice. It runs a writable Claude Code or Codex task and commits the resulting
file changes once. A pending base merge is also committed when it changes only
history, so the PR can become up to date even when no file contents change.
It retains the checkout for inspection and prints its path,
a diff summary, local validation results and a continuation command using
`--push --working-directory`. Nothing is pushed, and local preparation does
not confirm passing GitHub CI. The continuation assesses the local code again
and may make further edits when a code repair is supported. If existing local
commits complete the work and no actions remain, it can publish them after
read-only inspection without starting an editing task. The report records that
local validation commands were not run in that case.

With `--push`, `fix` publishes to the PR's head branch and verifies the new
commit's CI, retrying failures up to `--max-attempts` (3 by default). An agent
repair with failed or incomplete local validation stays in the checkout. An
already passing PR needs no code repair unless it has merge conflicts or is behind its
base, or the checkout has unpublished local commits. API models
support `diagnose` only. Agent selection, model, budget and per-task timeout
come from your existing `agent:` config; `--agent` overrides the selection.
Without a config, Claude is the default. A config containing only agent
settings is accepted by these commands.

The command checks for concurrent PR and base changes before committing or
pushing. If anything moved, its error identifies the changed fields and old/new
values; that attempt's edits remain local. It uses a Git lease to avoid
overwriting a concurrent push. It never merges the PR. Reviews, draft status, branch protection and other merge gates remain
visible even when CI passes. An empty or all-skipped check list does not
confirm passing CI. The wait is bounded per commit; a timeout or incomplete
check list is a failure, with any repair checkout retained for recovery.
`diagnose` exits 0 when its report completes even if it finds blockers;
`fix` exits 0 when a local repair is prepared or no code repair is needed;
with `--push`, exit 0 confirms passing CI and resolved code merge conflicts.
An unsuccessful preparation, repair or CI confirmation exits 1.
Both use 2 for invalid arguments and 130 for interruption. `--json` includes
errors and the retained checkout path when available. Local preparation sets
`prepared: true`, records local commit heads in `local_commits`, and includes
`diff_stat` and `publish_command`; `commits` continues to list pushed commit
heads only. A prepared local repair has `checks_passing: false`, since the PR
snapshot's checks describe the older remote commit.

Publishing a repair adds commits that Dependabot did not author. The `dependabot`
command therefore leaves that PR alone under its authorship policy; review
and merge the repaired PR yourself after its checks and remaining gates pass.
`pr diagnose` and `pr fix` are CLI-only and unavailable in the demo build.

### Rerun CI for a specific PR

Use this after reviewing a suspected transient failure or resolving an external
blocker such as an Actions billing limit:

```bash
deps-handler pr rerun acme/Storefront#123               # preview only
deps-handler pr rerun acme/Storefront#123 --apply       # rerun failed jobs and watch
deps-handler pr rerun acme/Storefront#123 --job 987654 --apply  # one Actions job
```

Without `--job`, the command reruns all failed jobs in each eligible workflow
run once. With `--job`, it selects that Actions job ID, which can differ from
the check ID. GitHub also reruns dependent jobs. The preview lists the verified
run, attempt, job and check IDs, with a command to select each job precisely.
This works without an AI agent or a config file and does not decide whether
the failure was transient. Diagnosis and repair never trigger reruns themselves.

Before each request, the command rechecks the PR head and the completed workflow
attempt. Commands suggested by diagnosis include `--head` and `--attempt` to
reject stale evidence. Missing identities, incomplete check lists and active or
superseded attempts stop the operation; external checks are reported without
being rerun. Applying requires repository write permission and Actions write
access. Requests are never retried automatically, including after an ambiguous
response: inspect Actions before trying again.

With `--apply`, each workflow has a bounded wait (`--wait-timeout 15m` by
default) for exactly the next attempt. The old attempt cannot count as success.
A final bounded wait lets the PR check list catch up with completed reruns.
A failed, unconfirmed or superseded attempt exits 1, as do remaining PR checks
that are not confirmed passing. Exit 0 confirms the observed CI, while reviews
and other merge gates remain separate. A preview exits 0 when it completes,
including when no eligible jobs exist. `--json` includes the selected jobs,
request outcomes, observed attempts, warnings and errors. Invalid arguments
exit 2 and interruption exits 130. Runs are processed serially; if one stops,
later runs are left untouched and earlier requests remain in GitHub.

### Evaluate PR diagnosis

Replay four frozen real-world PR cases through the same diagnosis service,
without reading live GitHub state:

```bash
deps-handler pr eval --list                  # list cases; no agent needed
deps-handler pr eval --agent claude          # run all four cases
deps-handler pr eval lyzma muse --agent codex --json > evaluation.json
```

The suite covers billing blockers, a vulnerable Go toolchain, browser failures
with artifact evidence, and mixed failures compared with the base commit.
It scores recommended actions, unsupported code repairs, omitted blockers and
selected evidence references. Expected answers stay outside the agent's
temporary checkout. No repository is fetched, edited or pushed; the model
backend may still use network access and incur its usual costs. Live model
evaluations are opt-in and separate from ordinary tests.
See [the evaluation guide](docs/diagnosis-evaluation.md) for scoring, limitations
and how to add a case.

### Try it without your repositories

The `demo` build replaces GitHub and the agent with fictional `acme`
repositories held in memory. It never reaches the network or reads your
config, token or verdicts, so `--apply` is safe to try:

```bash
git clone https://github.com/sglavoie/deps-handler && cd deps-handler
go run -tags demo .                              # help and a status pointer
go run -tags demo . status                       # compact Dependabot overview
go run -tags demo . dependabot --open --review --apply
go run -tags demo . verdicts
go run -tags demo . drift                        # version drift across the repos
go run -tags demo . drift --explain              # why each repo is behind
go run -tags demo . coverage                     # projects Dependabot misses
go run -tags demo . pr list
go run -tags demo . pr merge                     # preview merge gates
go run -tags demo . pr merge --apply
go run -tags demo . pr handle --repo acme/storefront --agent claude
go run -tags demo . pr handle --repo acme/storefront --agent claude --apply
```

With `just` installed, `just try …` runs the same demo. After the initial Go
dependencies are installed, it needs no network, GitHub login or installed
agent. Dependabot commands show five fictional repositories. The general PR
commands use a separate three-PR scenario in `acme/storefront`:

| PR | `pr handle` preview | `pr handle --apply` |
| --- | --- | --- |
| #430: checkout confirmation | would merge | approved and merged |
| #431: empty cart total | would repair | simulated repair pushed, CI checked, re-reviewed and merged |
| #432: guest checkout policy | blocked with a question | asks whether guests may check out or must sign in |

`pr merge --apply` merges #430 and reports the other two blocked. Repository-wide
`pr handle --apply` merges #430 and #431, leaving #432 blocked. Both commands
therefore exit 1, just as real runs do when eligible PRs remain blocked. Try
`just try pr handle acme/storefront#431 --agent claude --apply` for a successful
single-PR repair and merge example. Repairs, checks and agent answers are simulated; no git
or agent process runs. A retained demo checkout is an empty temporary directory.

Each invocation resets PR state; only demo verdicts persist in the isolated
`deps-handler-demo` cache directory. `pr diagnose`, `pr fix`, `pr rerun` and
agent-backed `pr eval` remain unavailable and name the three supported commands.
`pr eval --list` can still list its embedded cases. `just demo` records the GIF
with VHS, using a demo-local `dh` symlink.

## What counts as safe

The `dependabot` command and GitHub App merge a PR only when all of these hold:

- Dependabot opened it and wrote every commit: authored by its GitHub
  account, committed and signed by GitHub, with no `Co-authored-by`
  anyone else. The verified commits must include the current head. A PR
  anyone else pushed to is left alone.
- It is not a draft, and the repository is not archived and you can write
  to it.
- Every dependency it moves has a known semver bump, and the largest is
  within `max_update_type` (a grouped PR is as risky as its riskiest bump).
- Every check on its head commit passed, and at least one ran, unless the
  repo sets `require_checks: false` or `merge_without_checks_after`.
- GitHub reports it mergeable and clean, and nothing about it was cut off
  (over 100 commits or checks).

Safe PRs behind their base branch get a rebase request, one at a time per
target branch. Merges pin the head SHA and recheck repository state after
each merge; writes run serially and respect rate limits.

A [dependency hold](docs/behaviour.md#dependency-holds) set with `dh hold`
keeps a release from merging from the CLI however safe it is.

The exact rules, and how each failure, retry, interruption and rate limit
is reported, are in [How deps-handler behaves](docs/behaviour.md#what-counts-as-safe).

## Agent review

Some updates are safe in every way the policy can check but their size: a
bump over `max_update_type`, or one Dependabot records no semver size for
(a GitHub Action pinned by commit, a Docker digest). With `--review`, an AI
agent judges those:

```bash
deps-handler dependabot --review                # dry run: review, merge nothing
deps-handler dependabot --review --apply
deps-handler dependabot --agent codex --apply   # another agent; implies --review
dh dependabot --agent claude --apply --owner sglavoie --repo deps-handler --allow-major
deps-handler dependabot --agent api --review --review-parallel 1   # a local model
```

`--allow-major` explicitly requests agent review of major updates and also
works without `--review` or `--agent` (using the configured agent). An approved
major update can merge with `--apply` after the usual checks. `--agent` and
`--review` already request the same review path for major updates, so the flag
is optional with either one. A repository with `agent_review: false` still
excludes its updates from agent review.

The agent reads a shallow checkout of the PR, its release notes and its
diff, and answers `approve` or `reject` with its reasons. It runs
read-only, without your customizations and without a GitHub token:

- Claude Code with only the Read, Grep and Glob tools, no MCP servers,
  settings, `CLAUDE.md`, skills, plugins or hooks;
- Codex in its read-only sandbox, without your `config.toml` or rules;
- `api`: a model behind an OpenAI-compatible chat completions endpoint,
  such as one served locally by llama.cpp's `llama-server`, Ollama or LM
  Studio, which costs nothing per review. It runs no program: it reads
  the checkout only through three tools deps-handler implements (list,
  read and search), which cannot reach outside it. With `api.tools: false`,
  file access is disabled and any tool call fails the review. API verdicts
  must be a single JSON object after any thinking block or code fence;
  all verdict fields must be present with the expected types, with no
  duplicate fields. Ambiguous or incomplete replies require a fresh answer
  before they can approve a PR. Reasoning after the answer also requires
  a fresh answer. Filtered responses and missing or unsupported completion
  states fail the review, even when their text contains a valid verdict.
  Responses over 16 MiB also fail rather than accepting a truncated JSON prefix.
  Query parameters in `api.url` are preserved when requesting chat completions.
  Claude Code and Codex verdicts undergo the same field
  validation; malformed verdicts fail the review.
  Claude Code must also explicitly report a successful completed result;
  incomplete results and results reporting a limit or other failure cannot
  approve an update even if they contain a valid verdict. File reads and searches
  stop when the review is cancelled or its timeout expires.
  API file tools preserve leading and trailing whitespace in filenames,
  so they read the exact path requested.
  Searches report unreadable files or directories as errors instead of
  presenting partial results or claiming there were no matches.
  Search handles LF and CRLF line endings alike and reports no matches
  for empty files.

Read-only is not confined to the checkout for Claude Code and Codex: they
can read any file your user can, and what an agent reads goes to its
model provider (for `api`, wherever `api.url` points).
[Agent review](docs/behaviour.md#agent-review) says exactly what each
agent can reach.

With `--apply --post-review`, deps-handler posts the reviewer's decision,
reasoning and concerns as a PR comment before merging or leaving the
reviewed PR alone. Without `--post-review`, no review is posted.
Cached verdicts are posted too; an identical comment by the current GitHub
user among the PR's latest 50 comments is reused. Review failures get an
explanation as well. If posting fails, processing that repository stops
without merging the PR and the run exits `1`; a later run can retry using
the cached verdict. Dry runs and repositories in report mode post no comments.
Reviewer text is escaped so Markdown images, links and bare URLs cannot
publish external resources; mentions and bot commands are neutralized too.

On a terminal, a live status line on stderr shows the active repository or
agent review, completed repository count and elapsed time. PR discovery
shows repositories read so far; agent and CI waits keep animating beneath
the existing progress messages. Redirect stderr to disable animation.
Tables, lists, Markdown and JSON on stdout keep their usual format.

The agent never merges anything: an approved PR goes through every check
again before it merges. Reviews run after their repository's other
merges, four at a time (`--review-parallel`), at most 10 per run
(`--max-reviews`). Verdicts
are cached for 14 days in `~/.local/state/deps-handler/verdicts.json`, so a
scheduled run does not pay twice for the same update; a new version or a
change of head, base commit or target branch is always reviewed again.
`deps-handler verdicts` lists them and `deps-handler verdicts forget
acme/Storefront#42` drops them. Set
`agent_review: false` on a repo to keep the agent out of it.
Every verdict is pinned to the reviewed head and base commits. The verdict
table shows PR references and relative review/expiry times. Current cache
entries have no structured dependency details, so the table uses PR references
alone; raw update keys remain available in `--list` and `--json`.

Overlapping review runs cannot share checkouts, even when they use different
state directories for their verdict caches.
The App also locks each installation's review files across processes. A
conflicting server or `server -once` run fails review setup and can retry;
updates that pass the ordinary merge policy can still proceed.
Uninstall cleanup uses the same lock and removes retained checkouts,
verdicts and recovered cache files, including when reviews are disabled
in the server configuration.

Cache keys quote dependency names and versions so separators in either
cannot reuse another update's approval. Older keys, including those created
before github.com host validation, are not reused, so upgrading requires
one fresh review per update. Forgetting a full update
key removes only that exact update; only repository names ignore case.

## What needs attention

Under each repo the report lists, without acting on them:

- **repo-wide failures**: a check failing on every Dependabot PR that ran
  it targeting the same base branch (and that ran on at least half of
  that branch's PRs), which points at the base branch rather than the
  updates; the report names that branch. Only PRs Dependabot alone wrote,
  whose checks ran on their head commit, count towards either;
- **incompatible updates**: a PR failing its own checks, with the
  `pr diagnose` command to produce a repair plan and the alternative
  `@dependabot ignore …` command that would stop it coming back (only for
  PRs Dependabot alone wrote, whose checks ran on their head commit);
- **held majors** and **held minors**: updates that would merge, rebase or
  wait (for their checks, say) but for `max_update_type` (minors only
  under `max_update_type: patch`);
- **held updates of unknown size**: updates that would merge, rebase or
  wait but for Dependabot not recording a semver bump (a GitHub Action pinned by commit,
  a Docker digest), when no agent reviewed them;
- **review required**: branch protection wants an approving review, which
  deps-handler never gives;
- **behind**: safe PRs behind a base branch that must be up to date, left
  for a human to rebase under `dependabot_commands: false` (for runs as a
  bot, whose `@dependabot` commands Dependabot ignores);
- **stalled rebases**: a rebase request Dependabot ignored for a day, with
  `@dependabot recreate` as the fix;
- **no checks**, **read-only** and **archived** repositories (no checks
  counts only PRs Dependabot alone wrote, not drafts, archived ones or ones
  whose head commit is under 30 minutes old, on which CI may not have
  started yet, and a PR whose every check was skipped as having none);
- **truncated**: more than 100 open Dependabot PRs, so only the oldest 100
  were evaluated; newer ones wait until older ones close;
- **agent rejected** / **agent failed**: an update the agent judged unsafe,
  with its concerns, or could not review.

See [report findings and incomplete responses](docs/behaviour.md#report-findings-and-incomplete-responses)
for the detailed diagnosis and repository discovery guarantees.

The default Dependabot table adds status glyphs even without color, groups
matching findings, and puts suggested commands on their own selectable lines.
For example, this excerpt from `just try dependabot --open` shows two policy
holds together:

```text
acme/billing  (squash, up to patch, checks required, write access)
╭─────┬────────┬────────┬────────────────────────────────────┬────────────────────────╮
│ PR  │ UPDATE │ STATUS │ REASON                             │ TITLE                  │
├─────┼────────┼────────┼────────────────────────────────────┼────────────────────────┤
│ #57 │ minor  │ · skip │ minor update exceeds limit (patch) │ stripe 17.2.0 → 17.4.0 │
│ #58 │ major  │ · skip │ major update exceeds limit (patch) │ express 4.21.1 → 5.0.1 │
│ #61 │ patch  │ · skip │ failing checks: test               │ jest 29.7.0 → 29.7.1   │
╰─────┴────────┴────────┴────────────────────────────────────┴────────────────────────╯
  needs attention:
    - held by policy: #57 (minor), #58 (major) — allow with max_update_type, or run with --review
    - #61 (patch) fails test — suggest:
      deps-handler pr diagnose acme/billing#61 --list > repair.md
      @dependabot ignore this patch version
```

Suggestions appear immediately below the finding, followed by any PR list
or details. For example, `just try dependabot -r gateway` includes:

```text
    - branch protection requires an approving review, which deps-handler never gives — suggest:
      approve these PRs, or let Dependabot PRs merge without review
      PRs: #207
```

Unknown-size holds stay on separate lines to preserve their singular wording.

Single-dependency titles use `name old → new` only when commit metadata
explicitly supplies both versions. Groups and updates missing that metadata
keep their original titles. The demo supplies optional previous-version
metadata; real PRs without it retain their titles.

Dry runs keep their closing guidance and add elapsed time. The apply summary
keeps the config and repository filters in its follow-up command. For example,
a demo run scoped to `acme/search` ends with the following line (timing varies).

```text
done in 0s · 1 needs you: go run -tags demo . dependabot --repo acme/search --open
```

The count is findings, including each finding grouped into a shared line.
Suggestions use `dh` when launched through the installed `dh` executable or
symlink. Shell aliases such as `alias dh=deps-handler` expand before launch,
so their suggestions still use `deps-handler`. `--list`, `--json` and
`--markdown` retain their existing output.

## Scripting

A dry run never writes to GitHub, so `deps-handler dependabot` is safe to
schedule (with `--review` it still runs the agent, and caches its
verdicts for a later `--apply`). The exit status is:

- `0`: every repository was processed and every write succeeded;
- `1`: a repository could not be processed, a merge or rebase request
  failed, an agent review could not be done, or the report could not be written;
- `2`: the command line is wrong, and nothing ran;
- `130`: interrupted (Ctrl-C, `SIGTERM` or `SIGHUP`).

A failed review still makes the run exit `1` if the PR closes or changes
before the next repository read; its failure remains in the report.
An answer returned after its review times out or the run is cancelled is
discarded and cannot become a cached approval for a later run.
`init`, `repos` and `verdicts` also exit `1` if their output cannot be
written, including confirmations after a config or cache change.

Report commands (`dependabot`, `repos`, `drift`, `coverage`, `verdicts`, and `pr list`, `merge`,
`handle`, `diagnose`, `fix`, `rerun`, `eval`) default to bordered tables, with
colors on a terminal and wrapped cells for long values. Use `--list` for the original output or `--json`
for machine-readable output; `--table` explicitly selects the default.
`--format table|list|json` selects the same modes. Conflicting output modes
exit `2` before any work begins.

`pr eval --list` still lists frozen cases without running an agent; use
`--format list` to select its original output layout, including when listing
cases. `pr diagnose --list > repair.md` saves the original Markdown handoff
for `pr fix --plan repair.md`. `dependabot --markdown` remains available and
cannot be combined with an output mode flag.

`dependabot --json` prints
`{"apply": bool, "results": [...]}`, one result per repository with its
policy, a decision per PR, findings, the writes made and warnings. Lists
are always arrays, never `null`. [Scripting](docs/behaviour.md#scripting)
describes every field and what each exit status covers. `dependabot --markdown`
prints each repository's section as GitHub Markdown instead, ready for an
issue or a CI job summary.

The library's JSON report also writes an empty result set as `"results": []`,
including when the caller supplies a nil slice.

On a terminal the report is colored; `NO_COLOR=1` or `CLICOLOR=0` turns
color off and `CLICOLOR_FORCE=1` keeps it when piped.

## Config

The config lives at `~/.config/deps-handler/config.yaml`, or under
`$XDG_CONFIG_HOME` when that is set; `-c` names another file, and
`deps-handler init` writes the commented
[`config.example.yaml`](config.example.yaml) there. Defaults: squash,
patch and minor only, checks required, agent review allowed (it only runs
with `--review`), Claude as the agent. Every policy field under
`defaults` can be overridden per repo:

```yaml
defaults:
  max_update_type: minor
repos:
  - acme/Storefront
  - repo: acme/Billing
    max_update_type: patch
  - repo: acme/Mirror
    skip: true              # left out unless named with -r
```

`deps-handler dependabot -r Billing` runs one repo and `--owner acme` every repo
of an owner. [Config](docs/behaviour.md#config) has every rule.
A `skip:` field with no value (including `null` or `~`) is an error;
use `true` or `false`, or omit the field to include the repository.

A repository can also set its own policy in `.github/deps-handler.yml` on
its default branch, and an owner for all its repositories in
`deps-handler.yml` in its `.github` repository. They take the policy
fields `defaults` takes, plus `mode: report` to have the repository only
reported on, even by `dependabot --apply`:

```yaml
# .github/deps-handler.yml
max_update_type: patch
mode: report
```

The owner's file overrides your `defaults`, the repository's file
overrides its owner's, and your entry for the repository overrides both.
`deps-handler repos` shows your config alone; a run reads the files, and
its report names those it used.
Errors reading those files stop the repository from being processed;
only an absent file or an unambiguously missing repository inherits policy
without a file. A concurrent rate-limit error is still reported.
An incomplete policy response with missing repository or file fields also
stops processing; only explicit absence allows policy inheritance.
Policy text also requires explicit confirmation that it is neither binary
nor truncated; missing or null flags stop processing.

Recursive YAML merge aliases are rejected in both local config and
repository policy files.

`init --force` backs up the existing config before replacing it. If writing
the replacement fails, it restores the backup only when the destination is
still absent. A config created by another process is preserved, and the
error names the retained backup if restoration fails.

## As a library

The engine the CLI runs is importable from `pkg/`: `runner` drives a run
over a `github.Client`, with `policy`, `config`, `review` and `report`
behind it. Until 1.0 its API may change in any release; pin a version.
The same `Runner` can run successive passes: each `Run` reloads owner
policies and starts with a fresh review budget and rate-limit state. Calls
to `Run` must not overlap other `Run` or `RunRepo` calls on that runner.
Custom clients must normalize check states to the `github.CheckState`
constants; empty or unrecognized states block merging even when checks
are optional, an agent approved the update, or a newer check would otherwise
supersede the unrecognized one.
Custom clients must return a known `github.PRState` when reconciling a merge;
empty or unrecognized states leave the outcome uncertain and report an error.
The review cache copies verdict concerns on storage and retrieval, so callers
can edit their own copies independently. Failed cache writes leave the
in-memory verdicts unchanged. Codex and API reviews accept
absolute or relative checkout paths, including `.` for the current directory.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md), and [SECURITY.md](SECURITY.md) to
report a vulnerability.

Maintainers can tag and publish a version with `just release patch`
(or `minor` / `major`); see [Releasing](CONTRIBUTING.md#releasing).

## License

[MIT](LICENSE)
