# How deps-handler behaves

The [README](../README.md) says what deps-handler does; this page holds the
details: every rule a PR must pass, how failures and rate limits are
handled, what the agent can and cannot see, the exit status and JSON
output, and every config rule.

## What counts as safe

The `dependabot` command and GitHub App merge a PR only when all of these hold:

- opened by Dependabot, and every commit is authored by Dependabot's own
  GitHub account (a commit whose author only bears Dependabot's name or
  email, or has no author, does not count), committed by GitHub itself
  and signed with GitHub's key, as Dependabot's commits are, and has no
  `Co-authored-by` trailer naming
  anyone else (a PR anyone else pushed to is left alone, even one forging
  Dependabot as the author);
- not a draft; the repository is not archived and you have write access;
- every dependency in the commit metadata has a known semver bump, and the
  largest one is within `max_update_type` (a grouped PR is as risky as its
  riskiest bump; a commit message holding more than one
  `updated-dependencies:` block, as the release notes Dependabot quotes
  could forge, or none after a `---` line, is of unknown size);
- every check on the head commit passed, and at least one ran unless the
  repo sets `require_checks: false` (a skipped or neutral check blocks
  nothing but does not count as one that ran, so a commit whose checks
  were all skipped has none; a check GitHub marked stale after it sat
  unfinished for 14 days blocks the merge until it is rerun; a commit less
  than 30 minutes old with no checks yet waits for CI to start). With
  `merge_without_checks_after: 1h`, a commit that has gone an hour without
  any check merges anyway, for repos whose CI only runs for some paths; it
  never waits less than those 30 minutes, so a shorter setting acts as
  `30m` (and the resolved policy says so). This wait uses the head commit's
  timestamp, regardless of its position in the commit list. If that
  timestamp is missing, the PR waits instead of qualifying for the timeout
  exemption, and is not diagnosed as having no CI yet. A check run counts
  as superseded only by a newer run of the same name from the same workflow, app and
  event, as when concurrency cancels it: a `test` job failing in one
  workflow is not excused by a `test` job passing in another, nor a `push`
  run failing by the `pull_request` run of the same workflow passing, nor
  any run by a newer one that was skipped or neutral, and a
  commit status and a check run never stand in for each other. Both runs
  must identify their name, suite, app, workflow and event before one can
  supersede the other. Checks missing any of these, including checks from
  apps that supply no workflow identity, are all kept;
- GitHub reports it `MERGEABLE` and `CLEAN` (or `HAS_HOOKS`); an
  unrecognized mergeability value blocks both merging and rebase requests;
- nothing was cut off: a PR with more than 100 commits or 100 checks is
  skipped rather than judged on partial data. A PR with no commits to
  verify is also skipped, even if an agent approved it. If the current
  head is missing from the verified commits, the PR waits for a later
  run, even when checks already match that head.

Missing or blank dependency names invalidate the metadata for the whole
commit, requiring agent review or manual handling. Metadata containing
multiple YAML documents or malformed trailing YAML is also rejected rather
than graded from its first document alone.

Missing or unrecognized check types, statuses and completed-check conclusions
block action, even when a newer check passed. An unknown check state cannot
replace an earlier result, so known failures remain visible in reports while
the unknown state blocks merging.

Missing mergeability or merge-state values get the same bounded retries as
`UNKNOWN`. If they remain unresolved, the PR waits without merging.

A safe PR that is only `BEHIND` its base branch gets one `@dependabot rebase`
comment per head commit, one PR at a time per target branch: while a PR can
merge, is up to date and waiting on CI, or has a rebase pending, the others
targeting that branch wait (`queued behind #N`). If the base branch must be
up to date, each merge puts
every other PR targeting that branch behind again, so rebasing them all at
once would rerun CI on each for every merge. Independent target branches
have separate queues. A rebase request Dependabot has not acted on within a
day stops holding the queue: that PR is left for a human and the next one is
rebased. A request with the same timestamp as the head commit counts as
pending too: the timestamp cannot establish that it preceded the commit.
Rebase requests recognize your login regardless of capitalization.
When the head timestamp is missing, the PR waits without requesting another
rebase or treating historical requests as stalled. It does not hold the
rebase queue while waiting for that timestamp.
The same applies when GitHub reports existing comments but returns an empty
comment page: the PR waits without requesting another rebase or holding the queue.
Only a PR's latest 50 comments are read: when even the oldest of
them is at least as recent as its head commit, a request may hide among the rest, so
the PR is not asked again but waits as if one were pending, and is left for
a human a day after that oldest comment.
A PR whose merge or rebase request failed also releases the queue for the
rest of that run, even if its checks restart or GitHub recomputes its
mergeability afterward.
A PR whose `BLOCKED` merge state requires an approving human review also
releases the queue while waiting for checks, since CI finishing alone cannot
make it merge. Once its review is approved, it holds the queue again while CI
finishes.

Dependabot takes commands only from users with push access, not from a
GitHub App or `GITHUB_TOKEN`. With `dependabot_commands: false`,
deps-handler posts none: a safe PR that is `BEHIND` is skipped, `rebase
left to a human`, and listed under a `behind` finding suggesting
`@dependabot rebase`. Nothing queues behind it, and a major that is behind
is still reported as held for its size. A PR that conflicts needs no
command: Dependabot rebases it on its own.

Merges happen one at a time per repository, with the head SHA pinned,
re-reading state after each. A merge GitHub rejects with 405 or 409, as it
can right after another merge, is retried once. So is one that fails with
a 500, 502, 503, 504, a timeout or a connection closed or reset before GitHub
answered, which may have merged anyway: if the PR is no longer open when
the repository is read again, GitHub is asked whether it merged, and it is
reported merged, with the error GitHub gave, or failed if it was closed
without being merged. A successful HTTP response must explicitly report
`merged: true`; `merged: false` is a failed merge. A missing or malformed
confirmation is reconciled like a timeout. A PR state lookup must include
both its state and its merged flag, and they must agree: only `MERGED` with
`merged: true`, or `OPEN` or `CLOSED` with `merged: false`, counts. Missing,
null, unknown or inconsistent values fail the lookup.
GitHub can show such a PR open a
moment longer, so when its retry fails too, the repository is read once
more before the merge is reported failed. A PR that is still open but not
mergeable when it would be retried, after any of these failures, is never
left unreported: as the repository's pass ends, GitHub is asked again, and
the merge is reported merged if the PR merged and failed otherwise; if
GitHub cannot say, it is reported failed, with a note that it may have
merged unless GitHub refused every try with a 405 or 409. A merge in flight
when the run is interrupted is reported failed with `interrupted; may have
merged`, since there is no asking GitHub then, unless GitHub had already
answered it with an error status other than 500, 502, 503 or 504. One the
interruption keeps from its retry, after a failure that may have merged
it, reads `interrupted; may have merged after` that failure. A rebase
request in flight is reported requested, with a warning. Every request to
GitHub times out after a minute, so a hung merge cannot hold up the other
repositories' writes; a merge that times out is handled like a 504. A rebase request that fails
with a 500, 502, 503, 504, a timeout, a broken connection or unreadable JSON
in a successful HTTP response may have been posted all the same: it is
reported requested, with a warning, rather than failed, and a later run
asks again if it was not. An unreadable response to a successful rebase-comment
POST keeps its place in the rebase queue. A merge or comment GitHub refuses for a rate limit
is made again after the pause GitHub asks for, up to two minutes; other
writes wait meanwhile, since the limit applies to the user. When GitHub
asks for a longer pause, or refuses the write again (`rate-limited again
after waiting 20s`), no further merge or comment is sent in that run, as
writing on through a rate limit is what GitHub penalises: each is reported
failed (`not sent`), and the next run tries again. The merges left in a
repository's pass are then all reported so at once, without reading the
repository again for each. Up to ten repositories are
processed at once (`--parallel`), but merges and comments are never sent
concurrently.

`Retry-After` accepts either seconds or an HTTP date. A date in the past
needs no pause. Invalid values fall back to the other rate-limit signals;
numeric values too large to represent are treated as over the wait cap,
so they cannot overflow into an immediate retry.

PRs not opened by Dependabot are never fetched: the query asks GitHub only
for `author:app/dependabot`, and the author is checked again locally.

## Report findings and incomplete responses

Truncation findings remain visible with `--open`, even when every PR on
the fetched search page has closed since GitHub indexed it. An incomplete
search is not reported as having no open PRs.
Missing search results, counts or lists, and unknown states on returned PRs,
fail the repository read instead of silently hiding PRs.
Null or unidentified search items, non-positive PR numbers and search counts
smaller than the returned list also fail the read, so `--open` cannot hide
an incomplete response as a repository with nothing to process.
Missing or null archive and draft flags also fail the read rather than
treating a repository as active or a PR as ready for merging.
Missing commit, check or comment lists or totals also fail the read, as do
totals smaller than the returned lists. Incomplete responses cannot establish
that all commits and checks were verified or that no rebase was requested.
A missing check-summary field also fails the read; only an explicit null
means the head has no checks, even when checks are optional.

Repository discovery rejects missing lists or pagination fields and missing
or repeated continuation cursors. It also rejects null or unidentified
repository entries, missing archive or fork flags, and omitted permission
or Dependabot-config lookups. Explicit null permissions and config lookups
remain valid and are filtered normally. If a later page is incomplete,
`init --discover` fails instead of writing a partial repository list.

Failure diagnosis compares checks by name and their available app, workflow
and event identities, keeping commit status contexts separate from check runs.
A same-named job from another source cannot establish or hide a shared
failure, and a shared failure does not hide an update's separate failing job.
Incomplete check lists are excluded from failure and no-checks diagnoses:
unread checks may include a passing rerun or the only check that ran.

## Agent review

Some updates are safe in every way the policy can check but their size:
a bump over `max_update_type` (a major one, or a minor one under
`max_update_type: patch`), or an update whose size Dependabot does not
record as semver (a GitHub Action pinned by commit, a Docker
digest). With `--review`, `--agent`, or `--allow-major`, deps-handler asks
an AI agent about those, once everything else about them would let them
merge or rebase:

```bash
deps-handler dependabot --review                # dry run: review, merge nothing
deps-handler dependabot --review --apply
deps-handler dependabot --agent codex --apply   # another agent; implies --review
deps-handler dependabot --allow-major --apply   # configured agent reviews major updates
```

`--allow-major` makes the major update review path explicit and implies
`--review`; `--agent` and `--review` already include major updates. The flag
does not override `agent_review: false` or any other merge check.

The agent gets a shallow checkout of the PR's head commit (kept under
`~/.cache/deps-handler/checkouts`, readable by you alone, and reused), the PR description with
Dependabot's release notes and changelog, and the diff. It looks for
breaking changes upstream and how the repository uses what changed, then
answers `approve` or `reject` with its reasons. It runs read-only:

- Claude Code: `claude -p --restricted --safe-mode --strict-mcp-config`
  with only the Read, Grep and Glob tools, no MCP servers, no settings
  files and none of your customizations: no `CLAUDE.md` (yours, or one in
  the checkout or its vendored code), skills, plugins, hooks, or custom
  commands or agents. It still logs in as you do;
- Codex: `codex exec --sandbox read-only --ephemeral --ignore-user-config
  --ignore-rules`, which can run read-only commands but not write or reach
  the network. It does not load `config.toml` or execpolicy rules, which
  could add MCP servers (which run outside the sandbox) or let commands
  out of it; it still logs in from `CODEX_HOME`, but a model or provider
  set in that `config.toml` is not used: set `codex.model` instead;
- `api`: requests to an OpenAI-compatible chat completions endpoint
  (`api.url`, such as `http://127.0.0.1:8081/v1` for a local
  `llama-server`), with no program run. The model gets the prompt and,
  unless `api.tools: false`, three tools deps-handler implements:
  `list_files`, `read_file` (at most 400 lines at a time) and `search` (a
  regular expression, at most 200 matching lines). Every path they take
  is resolved, symlinks included, and refused unless it stays inside the
  checkout and outside its `.git` (in any case, as macOS ignores it);
  searches do not follow symlinks. With `api.tools: false`, any tool call
  fails the review without reading files or sending their contents. Tool
  calls in the final answer fail the review too. After
  at most `api.max_turns` rounds of tool calls (30 by default), or a reply
  that is not the answer, the model is asked once more for the answer,
  held to its JSON schema. A model that thinks aloud (`<think>`, or only
  `</think>` when its chat template opens the thinking) or fences its
  answer is read past that leading reasoning and the surrounding fence;
  what remains must be a single JSON object. Tags inside JSON strings
  remain literal text. Arrays, surrounding prose, reasoning after the
  answer and multiple JSON values require a fresh
  answer; an invalid final answer fails the review. The key, if the
  endpoint wants one, comes from the variable `api.key_env` names, never
  from the config. A local
  server usually answers one request at a time (`llama-server -np 1`):
  run with `--review-parallel 1`, or the reviews queue behind each other
  and the wait counts against each one's `timeout`. A local 27B model
  takes a few minutes per review.

All three agents' verdicts must contain every field in the requested
schema, with the expected types and no duplicate or unknown fields.
Malformed CLI verdicts fail the review; the API agent requests a fresh
answer once, then fails if that answer is malformed too.

Neither gets a GitHub token: `GH_TOKEN`, `GITHUB_TOKEN`,
`GH_ENTERPRISE_TOKEN` and `GITHUB_ENTERPRISE_TOKEN` are removed from the
agent's environment. For the CLI agents, read-only is not confined to the
checkout, though: Codex's sandbox lets it read any file your user can, such as
`~/.config/gh/hosts.yml` (where `gh` keeps its token when no keyring
holds it) or SSH keys, and whatever an agent reads goes to its model
provider. On Linux that includes the environment of your other processes
under `/proc`: deps-handler's own, with `GH_TOKEN` or `GITHUB_TOKEN` if
you set one, and that of a git fetching another PR's checkout meanwhile
(reviews run four at a time by default), which holds the token deps-handler fetches
with. Something that looks like a GitHub token (`ghp_`, `gho_`,
`ghu_`, `ghs_`, `ghr_`, `github_pat_`) in the agent's summary or
concerns is replaced by `[redacted token]` before it is cached or
reported, and so is one in an agent's error output. This includes stateless
installation tokens whose `ghs_` value contains an App ID and a JWT with
dots, underscores and hyphens. Control characters
other than newlines and tabs are dropped from both, and the text report
drops them from everything it prints, along with invisible format
characters such as bidirectional overrides and zero-width spaces, so an
answer a prompt injection shaped cannot carry escape sequences to your
terminal or reorder what the report shows.

The checks the agent is shown are the ones the policy judged, without runs
that a newer run of the same check in the same workflow, for the same
event, superseded. An agent is killed along
with every process it started when its review times out or the run is
interrupted (Ctrl-C, `SIGTERM` or `SIGHUP`; on Linux and FreeBSD the
kernel also kills the agent should deps-handler die without the chance),
and whatever it left running is killed when it finishes. A fetch that
fails is tried once more; a checkout that a killed review left broken is
repaired, or made again from scratch, but not one that only failed to
fetch while GitHub cannot be reached. Git LFS files are left as their
pointers.

The checkout's git works on the checkout alone, and runs none of your
hooks: it is made without your `init.templateDir` template, and git runs
there with `core.hooksPath=/dev/null` and `core.fsmonitor=false`.
Local Git commands also ignore system and global configuration, including
file filters that `.gitattributes` could otherwise invoke. Network commands
retain settings for URL rewrites, proxies and credential helpers.
`GIT_DIR`, `GIT_WORK_TREE`, `GIT_INDEX_FILE` and the other variables that
would point git at another repository (such as `$HOME` under a dotfiles
setup) or add settings from outside your config files
(`GIT_CONFIG_PARAMETERS`, `GIT_CONFIG_COUNT`) are removed from its
environment and the agent's, and the GitHub token variables from both;
only `fetch` and `ls-remote` receive the token deps-handler fetches with.
It runs without a terminal and, unless you set `GIT_SSH_COMMAND` or
`GIT_SSH`, with
`GIT_SSH_COMMAND="ssh -o BatchMode=yes"`, which takes precedence over a
`core.sshCommand`: a remote your config rewrites to SSH fails at once
rather than wait on a host key or passphrase prompt until the review
times out.

The agent never merges anything. An approved PR is evaluated again and
merged (or rebased) like any other: Dependabot's signed commits, green
checks, mergeability and the pinned head SHA are all checked again first.
The report names the agent on the merge (`squash, approved by claude`).
If Dependabot pushes to a PR as its review starts, the new head is
evaluated and reviewed instead; a head that moves again is left for the
next run rather than counted as a failed review, and is not reviewed
again in this run however many times it moves. A diff GitHub refuses to
render as too large is left out of the review; one it fails to send, or
will not for a rate limit, is asked for again like any read, and the
review fails if it still cannot be had, rather than be cached without it.
A rejection is reported with the agent's concerns under "needs
attention"; a review that fails or times out leaves the PR alone and makes
the run exit 1. If the PR closes, becomes a draft or changes so that its
latest decision no longer carries that failure, the repository's `error`
preserves it, including when a later review succeeds. A review whose time
runs out while it fetches the PR or checks it out says so, rather than
blame the agent, which never ran. The PR's title, dependency names and versions, description
and diff are treated as untrusted: the prompt tells the agent they cannot
change its instructions, and fences them with markers carrying a random
token, so they cannot fake their own end. It says the same of files in the
checkout that come from the dependency, such as vendored code and
lockfiles.

Posting reviews is opt-in: `--post-review` for the CLI,
`DMC_REVIEW_COMMENTS=true` for the App. With it, in apply mode,
deps-handler posts the verdict's reviewer, summary and concerns
(including breaking changes) on the PR before acting on it.
Approvals say merging still depends on policy checks; rejections explain
why the PR is left for a human. A failed review posts its error instead.
This applies to cached verdicts too, including those produced by a dry
run. Dry runs and report-mode repositories never post these comments.

An identical explanation by the current GitHub user in the latest 50 PR
comments suppresses another post. The comment identifies the update,
target branch, and reviewed head and base commits, so a new review after
a rebase can post another explanation. Comments posted during the run
are remembered even if GitHub has not returned them yet. Older comments
outside the fetched window cannot suppress a new post.

Review comments use the same serialized, rate-limit-aware writes as
merges. If GitHub cannot confirm the post succeeded, the repository stops
with an error before merging, even when the response timed out and the
comment may have been posted. The next run checks the PR comments before
retrying and can reuse the cached verdict. Reviewer text has tokens and
control characters removed, mentions neutralized, and unusually long
explanations truncated to fit a GitHub comment. Markdown links and images
are escaped and bare autolinks are broken, so untrusted reviewer text
cannot publish external resources. This also applies to cached verdicts.

Reviews run after their repository's other merges, four at a time
(`--review-parallel`), at most `--max-reviews` (default 10) per run. A
repository reviews its PRs one after another, so more reviews than
`--parallel` never run at once. Verdicts are kept for 14 days in
`~/.local/state/deps-handler/verdicts.json`, keyed by the PR (ignoring the
case of `owner/name`), the target branch (case-sensitive), the reviewed head
and base commits, and the versions it moves to. Keys carry a `v4` marker and
quote each dependency name and version,
so embedded separators cannot identify a different update. Older cached
verdicts are not reused: each update needs one fresh review after upgrading.
The key leaves out the agent, so a verdict one agent gave is
reused when another runs on the same code. Both approvals and rejections
need a fresh review when the head or base commit changes.
A verdict that cannot be saved is
reported as a warning (and under `warnings` in `--json`); a verdict file
that cannot be read is moved aside to `verdicts.json.corrupt-TIMESTAMP`
(with `-2`, `-3`… added should one be found twice in a second),
with a warning, and the cache starts empty, whether that is found as the
run starts (the warning then comes with the first repository's result,
which `--open` does not hide) or when it saves a verdict. `deps-handler verdicts` lists
them, optionally only for some repositories or PRs (exiting 1 when one
matches nothing), with `--json` for their concerns; its `HEAD` column
(`head_oid` in `--json`) is the commit each verdict holds for; an
expired verdict is neither listed nor forgotten. `deps-handler verdicts forget acme/Storefront#42` (or a whole
`owner/name`, or one full update key from `verdicts --list` or `--json`) has those updates
reviewed again on the next run; anything else is a usage error (exit 2).
An update target matches the full key exactly, including the case of its
branch, dependencies and versions; only the repository name ignores case.
The default verdict table shows the PR reference instead of the cache key,
with relative `REVIEWED` and `EXPIRES` times (such as `5d ago` and `in 9d`).
Current cache entries lack structured dependency metadata, so they use the
PR-only fallback; dependency details are not inferred from opaque keys.
`--list` retains raw keys and absolute dates, and `--json` is unchanged.
Both complete the repositories and PRs that have verdicts. Only one
`--review` run works at a time: a second one, such as an overlapping cron
job, fails at once rather than share the checkouts. The checkout lock lives
beside them at `$XDG_CACHE_HOME/deps-handler/checkouts.lock` (by default
`~/.cache/deps-handler/checkouts.lock`), so separate state directories cannot
allow concurrent reviews of the same checkout. The state directory's
`review.lock` is also held for compatibility with earlier versions.
Each `--review` run
removes the checkouts of repositories not in its config that no review
used for 30 days, so runs with different configs can share them; one it
cannot remove is reported as a warning, and the run goes on.

Agent review needs Linux or macOS, for file locks and process groups:
elsewhere `--review` fails before reviewing anything. `deps-handler
verdicts` works everywhere.

Configure the agent under `agent:` in the config. `claude.config_dir` is
passed as `CLAUDE_CONFIG_DIR`, picking the Claude Code account and
settings to use; `codex.home` is passed as `CODEX_HOME`. Left unset, as
in the example, the agent gets whichever your environment sets. Set
`agent_review: false` on a repo to keep the agent out of it; its report
header then says `no agent review`. When every repo a run selects sets it,
`--review` says so and runs without the agent, which need not be
installed. `--max-reviews` or `--review-parallel` without `--review`,
`--agent`, or `--allow-major` is an error.

## Status and first run

`deps-handler status` evaluates the same configured repositories as a Dependabot
dry run, skipping `skip: true` repositories. It never writes to GitHub, runs an
agent, or uses cached agent verdicts. It shows one line per repository with open
Dependabot PRs, then totals and a single next command. Each PR counts once:

- **would merge**: the policy permits merging and the repository is not in
  `mode: report`;
- **waiting**: a transient wait, or a safe rebase that has yet to be requested;
- **held**: other skipped PRs, including merge/rebase candidates in `mode: report`;
- **failing**: PRs with failing checks, counted once even if several checks fail.

Failing checks take precedence over the other counts. Repository read errors
remain visible and exit 1; their stale decisions are excluded from totals.
Warnings and findings also keep a repository visible. Finding counts are
observations needing attention, not additional PRs. No open PRs is a successful
result. The next command is `dependabot --apply` when something can merge,
otherwise `dependabot --open` for details. Explicit `-c` paths are preserved.

`status --owner NAME` (repeatable) limits the overview to the configured
repositories of those owners, as `dependabot --owner` does, and the next command
keeps the same `--owner` flags. An owner the config has no repository of is a
usage error (exit 2).

`status --json` is identical to `dependabot --open --json`, with `apply: false`
and complete repository results. It uses the shared output flags and conflict
checks. Both `--table` (the default) and `--list` show the compact text view.
Status has no `--apply` or review flags. Its exit codes follow the dry run:
0 for successful evaluation, 1 for processing/output errors, 2 for usage errors,
and 130 for interruption. Failing CI alone does not make the command fail.

### Status by package

`status --by-package` groups the same pending PRs by the update they propose:
one row per package, ecosystem and version transition, with its PRs in the four
buckets above and the distinct repositories counted apart, so three failing PRs
in one monorepo read `3 in 1 repo`, not three independent failures. Rows with
failures in the most repositories come first, and each update failing in two or
more repositories is named below the table. The next command drills into the
first row, keeping `--owner`.

`status --package NAME` (repeatable; `ecosystem:name` picks one ecosystem, as
for `drift`) lists each transition of that package as its own block: every PR
with its bucket, failing checks or hold reason, and each failing check name
shared by two or more repositories within that transition. A shared check name
is a clue, not a cause; the view ends with a `pr diagnose` command for its first
failing PR. Both views derive from the results `status` already fetched; they
change nothing, and merge policy and reviews are unaffected.

How updates are matched:

- Package, versions and grouping come from Dependabot's commit metadata
  (`updated-dependencies`), never from PR titles. A missing previous version is
  shown as `?` and kept apart from transitions with a known one.
- The ecosystem comes from Dependabot's branch name
  (`dependabot/npm_and_yarn/...` is `npm`, `github_actions` is `githubactions`,
  `go_modules` is `golang`, `pip` and `uv` are `pypi`), named as `drift` names
  them. A branch without that layout, as with a custom separator, gives `?`,
  kept apart from known ecosystems; a bare `--package` name still finds it.
- A grouped PR is listed under each package it updates and counted once per
  update, however many of its commits list it; the drill-down notes that its
  outcome is shared with its other updates and names the group.
- A PR whose commits carry no dependency metadata is listed apart as "not
  grouped", with its title in the drill-down for recognition. A PR with some
  commits lacking metadata, such as a human fix, stays in its groups and is
  marked as such.

Repository read errors and warnings stay visible, a failed read still exits 1,
and its stale decisions are not counted. Both views are text: `--table` and
`--list` print the same, and `--json`, as well as giving both flags together,
is a usage error (exit 2); `status --json` remains the full result to script
against.

### Dependency holds

A hold pauses one release of a package everywhere the CLI runs, while the
other updates keep moving:

```sh
dh hold npm:typescript@5.8.0 --for 7d --reason "Breaks typechecking"
dh holds                                  # active holds, with reason and expiry
dh status --package npm:typescript        # each PR, held ones with the hold
dh dependabot --apply                     # merges everything else
dh unhold npm:typescript@5.8.0            # lift it before it expires
```

- An update is named `ecosystem:name@version`, by the version it updates
  **to**, and matches as `status --by-package` identifies updates: the
  ecosystem from Dependabot's branch name (`npm`, `pypi`, `golang`, ...; the
  aliases `drift` takes, such as `node` or `go`, work too), the name without
  case, and the exact version from the commit metadata. The version follows
  the last `@`, so scoped names work: `npm:@types/node@22.0.0`. A PR whose
  branch names no ecosystem (`?` in the package views) matches no hold.
- A hold applies in every configured repository, whatever version a PR
  updates from. A grouped PR is held whole when any of its updates is. A
  newer release, such as `5.8.1`, is not held.
- `--for` takes days (`7d`) or a Go duration (`12h`, `90m`); it must be
  positive, and `--reason` must not be empty. Holding the same update again
  replaces its reason and expiry. `unhold` lifts holds at once and exits 1
  for an update with no active hold. An expired hold is not listed and no
  longer applies; nothing needs cleaning up.
- A PR that would otherwise merge, rebase, wait or go to the agent is skipped
  with `on hold: npm:typescript@5.8.0 until 2026-12-21 09:00 (Breaks
  typechecking)`. It counts as **held** in `status`, which lists each hold
  that keeps PRs back with their names; the package views show it as the
  PR's reason. A PR the policy skips anyway, as for failing checks, keeps
  that reason and bucket. A held PR is not reviewed, and no verdict, fresh or
  cached, merges it; it gets no rebase request, does not hold the rebase
  queue and raises no finding. Dry runs, `status` and `--apply` agree, and
  the hold still applies when a run evaluates a repository again after a
  merge.
- Once a hold expires or is lifted, the next run judges its PRs under the
  normal policy.

Holds live in `$XDG_STATE_HOME/deps-handler/holds.json`
(`~/.local/state/deps-handler/holds.json`): only `status` and `dependabot`
runs that share that state directory see them. A holds file that cannot be
read stops those runs (exit 1) rather than run without its holds. The GitHub
App, `pr merge` and `pr handle` ignore holds.

### Targeted merges

Once a release looks good, `dependabot --package` previews and applies it
alone, across the selected repositories:

```sh
dh status --package npm:typescript                # investigate the release
dh dependabot --package npm:typescript@5.8.0          # preview its merges
dh dependabot --package npm:typescript@5.8.0 --apply  # merge only those
```

- The release is named as `hold` names it, `ecosystem:name@version`, and
  matched the same way: ecosystem aliases, the name without case, scoped
  names such as `npm:@types/node@22.0.0`, and the exact version updated
  **to**, from any starting version. A newer release, such as `5.8.1`, is
  not matched. A malformed selector, or more than one `--package`, is a
  usage error (exit 2).
- Unlike a hold, a grouped PR qualifies only when **every** update it
  proposes is that release: TypeScript grouped with ESLint is left out. A
  PR with a commit Dependabot's metadata does not describe, or whose branch
  names no ecosystem, is left out too, never matched by its title.
- Every read of a repository, the first and each one after a merge, keeps
  only the matching PRs, within `--repo`, `--owner` and
  `--include-skipped`. The others are not evaluated or reported: they get no
  review, use none of `--max-reviews`, and get no comment, rebase request
  or merge. A repository with none says `no open Dependabot PRs update only
  npm:typescript@5.8.0`.
- Matching PRs meet the usual checks, policy, holds and agent reviews: a
  held release stays held. A dry run says that only the release's PRs were
  considered and that `--apply` acts on those alone; follow-up commands
  keep `--package`, and `--json` results carry it as `target`.
- Without `--package`, runs are unchanged. `status --package` keeps its
  own broader lookup (`typescript`, `npm:typescript`, repeatable).

### Canary rollouts

`--canary OWNER/REPO` beside `--package` tries the release in one repository
before the rest:

```sh
dh dependabot --package npm:typescript@5.8.0 --canary acme/api          # preview
dh dependabot --package npm:typescript@5.8.0 --canary acme/api --apply  # roll out
```

- The canary must be one of the selected repositories. It runs first,
  wherever the config lists it, with the usual policy, holds, grouped-PR
  matching, agent reviews and head checks, and only its PRs into the default
  branch count.
- With `--apply`, once it merged, the other repositories are not read or
  written (no review, comment, rebase or merge) until CI passes on the exact
  commit the merge landed on the default branch, as GitHub reports it for the
  merged PR. The PR head's checks or a newer branch tip do not count.
- CI passes when the commit's checks and statuses have all finished, none
  failed (cancelled and timed out count as failed; a rerun that passed
  replaces the failed run it reruns), at least one passed rather than being
  skipped, and the same result is read twice in a row, 30 seconds apart, so
  a workflow that registers late is not missed. No checks yet, pending ones,
  or a list that cannot be read or is incomplete are not a pass.
- The wait lasts up to `--canary-timeout` (30m by default); Ctrl-C stops it.
  Then the other repositories run as usual, in parallel, with eligibility
  checked afresh; the agent reviews of both stages share `--max-reviews`.
- The run stops with exit 1, leaving the others untouched, when the canary
  has no eligible PR (held, failing, none into the default branch, report
  mode), a merge fails, or CI fails, times out or cannot be confirmed. A
  merged canary stays merged; the message says so, and that a run without
  `--canary` rolls out to the rest once you have checked it.
- The dry run reads every selected repository but merges nothing and waits
  for nothing. It names the canary's PR, the merges elsewhere that would wait
  on it, and the `--apply` command, `--canary` kept.
- One canary and one release per run, with no rollback and no state kept
  between runs.

Bare `dh` or `deps-handler` prints help and makes no network requests, regardless
of config availability. On a terminal it appends a one-line pointer to `status`;
redirected output and explicit `--help` or `help` keep the normal help output.
The terminal hint preserves an invoked `dh` symlink and an explicit config path.

After writing a config, `init --discover` reports the total repository count and
wraps up to 20 names, followed by `… and N more` if needed. Every discovered
repository is still written to the config. The suggested next commands run
`status` for the compact overview or `dependabot` for the full dry run, preserving
an invoked `dh` symlink and an explicit config path. `--stdout` prints only
the config, without discovery guidance or counts. Discovery does not fetch open
PR counts; run `status` to see them.

## Version drift

`deps-handler drift` reads each selected repository's dependency graph and
groups its packages by version. Repositories are selected as `dependabot`
selects them: `skip: true` repositories are left out unless named with
`--repo` or added with `--include-skipped`. Nothing is written to GitHub.

**Source.** For each repository, drift asks GitHub to generate an SBOM of
the default branch (`dependency-graph/sbom/generate-report`), polls the
report URL GitHub returns (only an `api.github.com` fetch-report URL is
accepted) at the interval GitHub advertises for up to three minutes, and
downloads the finished SPDX document from the short-lived storage URL the
report redirects to. The download receives no GitHub credentials, and its
signed URL never appears in errors. Documents over 64 MiB are refused.
Four repositories are read at a time; a transient failure is retried once.

**Direct dependencies.** A package is direct when the repository's own
package (what the document `DESCRIBES`) `DEPENDS_ON` it. GitHub builds a
real tree for some ecosystems only; where it lists every package under the
repository, every package counts as direct. Without `--transitive`, npm
packages whose names hold an operating system followed by an architecture
(`@esbuild/linux-x64`, `lightningcss-darwin-arm64`) are also left out.

**Comparison.** Packages match on ecosystem and name, without case; Python
names are normalized as PEP 503 does. Versions are ordered as semver
orders them, after a `^`, `~`, `=` or `v` prefix, with trailing
wildcards (`4.*.*`, as GitHub records an action pinned to `v4`) and Python
pre-releases (`21.10b0`) understood. For PyPI packages, `2.9.0.post0`
follows `2.9.0`, and post-release numbers sort numerically.
Inequality constraints such as `<18.0.0` and `>=18.0.0` appear in the
version breakdown. Only orderable versions contribute to newest and behind.
Repositories with identical constraints are aligned.
The drift level compares the newest and
oldest orderable versions: a different first number is `major`, a
different second `minor`, anything else `patch`. Versions that cannot be
ordered, such as commits, sort after the others; with fewer than two
orderable versions the package is `unordered` and has no newest. A
repository is behind when it uses an older orderable version, even beside
the newest. Packages are listed by level, then by how many repositories
are behind, how many use the package, ecosystem and name.

**Filters.** Only packages two or more repositories use are shown
(`--min-repos`), and only drifting ones (`--all` adds the aligned).
`--ecosystem` takes package URL types or the aliases `go`, `actions`,
`pip`, `python`, `ruby`, `rust`, `php`, `node` and `dotnet`. `--package`
takes a name or `ecosystem:name`; naming packages also shows aligned ones,
lowers `--min-repos` to 1 unless it was given, and adds the version each
repository uses below the table.

**Cache and limits.** GitHub allows 100 SBOM reports an hour. Each SBOM is
kept for six hours in `drift-sboms.json` under the cache directory;
`--refresh` ignores it. Once GitHub refuses a report for its rate limit,
the repositories not yet read are reported as not read rather than asked.
An unreadable cache is replaced. A renamed or transferred repository is
read under its new name, with a note to update the config.

**Exit status.** 0 when every repository was read, 1 when one could not be
(its error is listed, and the others are still compared), 2 for usage
errors and 130 when interrupted. Drift alone never fails the command.
`--json` prints `{"repos": [...], "packages": [...]}`: each repository with
`cached`, `fetched_at`, `packages`, and `renamed_to` or `error` when set;
each package with `ecosystem`, `name`, `drift`, `newest`, `versions`
(`version` and `repos`), `repos` and `behind`.

**Explain.** `--explain` gives each repository using a package a reason.
The reference is the newest orderable version any selected repository
uses; a repository using only it reads `Newest among selected repos`. For a
repository behind, the jump is from its oldest orderable version to the
newest. The reasons, first match wins:

1. An open Dependabot PR that updates the package: its branch names the
   package's ecosystem (or no ecosystem) and the dependency metadata of a
   commit names the package, so a grouped update counts. With several, the
   one to the highest version is shown, and the others counted. The reason
   gives the PR's number, target, age, and the state of its latest checks
   (as `dependabot` reads them, superseded runs dropped): failing with the
   names of the failing checks and how long since the earliest of them
   failed on the head commit, pending, passing, or none, and conflicts.
2. The Dependabot config of the default branch, read as `coverage` reads
   it. No config is `no-config`. For npm, Go, Docker and Actions, the
   projects of that ecosystem are the candidates; with more than one, the
   `package.json` (with its workspace members') or `go.mod` that declares
   the package names its project. A project with no rule is `no-rule`, one
   set to `open-pull-requests-limit: 0` is `disabled`. A covering rule's
   `ignore` entries whose `dependency-name` (with `*` wildcards) matches
   rule the update out when they have no `versions` or `update-types`,
   when their `update-types` hold the jump's size, or when a `versions`
   range holds the newest version (`ignored`). A range is comparators
   (`>=`, `<`, `=` ...) joined by commas or spaces, alternatives split by
   `||`, or a version with wildcards (`19.x`, `19.*`, `19`) matching its
   prefix; other syntax, such as `^`, `~>` or Maven's brackets, leaves the
   reason `unknown` and says the rule may apply. An `allow` list naming
   only other dependencies is `not-allowed`. When no manifest names the
   package and the candidates disagree, the reason is `unknown` and lists
   them; when they agree, their reason stands. Packages several projects
   declare with different reasons are `mixed`. For other ecosystems, whose
   projects `coverage` does not locate, only a config without any rule for
   them settles it (`no-rule`).
3. Otherwise `unknown`, saying what is known: covered by which rule, no
   matching PR among those read (and how many open PRs GitHub left
   unread), the PRs or the config could not be read, or the versions
   cannot be ordered.

Each repository behind on any package is read once per run, four at a
time, whatever the number of packages: its open Dependabot PRs (the query
`dependabot` uses), then, only when some package has no PR, its tree,
config, workspace definitions and the manifests needed. Nothing of it is
cached. A read that fails is listed (`! repo: open Dependabot PRs not
read: ...` or `Dependabot config not read`), the other repositories are
still explained, and the command exits 1; `--list` writes those lines to
stderr. With `--package`, the table holds every repository using the
package; without it, one table holds the repositories behind across all
packages shown. `--list` prints `ECOSYSTEM PACKAGE REPOSITORY VERSION KIND
REASON`. `--json` adds to each package `explanations`: `repo`, `versions`,
`kind` (`newest`, `open-pr`, `ignored`, `not-allowed`, `disabled`,
`no-rule`, `no-config`, `mixed`, `unknown`), `reason`, `directories` when
known, and `pull_request` (`number`, `url`, `target`, `opened_at`, `draft`,
`checks`, `failing`, `failing_since`, `conflicting`, `other_prs`); each
repository gets `pull_requests_error` or `config_error` when a read
failed.

**Explain limits.** The SBOM names no manifest, so a package declared in
no manifest read (a transitive one, or in an Actions workflow or a
Dockerfile in a repository with several such projects) cannot be tied to
a project. The newest version is the newest among the selected
repositories, not the newest released, and an ignore is judged against
it. Dependabot's open-PR limit, schedules, security-only configs and
private registries are not checked: such a case reads `unknown`.

## Dependabot coverage

`deps-handler coverage` answers which parts of the selected repositories no
Dependabot version-update rule reaches. Repositories are selected as `drift`
selects them, and nothing is written to GitHub. Coverage means a rule
applies to a project; it promises neither a PR nor current dependencies.

**Source.** For each repository, coverage reads the default branch's name
and tree (GraphQL `defaultBranchRef`, then the recursive REST git tree),
`.github/dependabot.yml` or, failing that, `.github/dependabot.yaml`, and
the `package.json` and `pnpm-workspace.yaml` of each directory that holds
another JavaScript project. Four repositories are audited at a time.

**Projects.** A project is an ecosystem in a directory, counted once:

- `npm`: a directory with a `package.json` (`bun` instead when it also
  holds `bun.lock` or `bun.lockb`);
- `gomod`: a directory with a `go.mod`;
- `docker`: a directory with a file whose name holds `Dockerfile` or
  `Containerfile`, any case, other than a `.dockerignore`;
- `github-actions`: `/` for workflows in `.github/workflows`, and each
  directory with an `action.yml` or `action.yaml`.

Files under `node_modules`, `vendor` and `testdata` directories are fixtures
or installed code and are ignored.

**Workspaces.** A JavaScript project whose nearest enclosing project's
`workspaces` (a list, or yarn's `{packages: [...]}`) or `pnpm-workspace.yaml`
`packages` claims it is a workspace member: the root's rule carries its
updates, so it has no row and is listed under the root's
`workspace_members`. `*` matches within a path segment, `**` across them,
and a `!` pattern excludes. A `package.json` no workspace claims is an
independent project. When a candidate root's definition cannot be read or
parsed, a project not otherwise covered is `Uncertain`.

**Rules.** An `updates` entry applies to a project when its
`package-ecosystem` matches and its `directory` is the project's directory,
or one of its `directories` is or matches it as a pattern (`*`, `**`).
`directory` takes no patterns, as Dependabot documents. For
`github-actions`, `/.github/workflows` counts as `/`. A matching rule makes
the project:

- `Covered`, unless one of the following holds;
- `Disabled` when it sets `open-pull-requests-limit: 0`, which turns
  version updates off on purpose;
- `Uncertain` when its `target-branch` is not the default branch, since
  only that branch's manifests are then checked.

A project no rule matches is `Missing`, as is every project of a repository
without a config. A config that is not YAML, lacks `version: 2`, or has an
entry without an ecosystem or a directory is an audit error, as Dependabot
would refuse it too.

**Suggestions.** Missing projects get YAML grouped by ecosystem, one
`directory` or several `directories` with a weekly schedule: entries to add
under the existing `updates` key, or a complete `version: 2` config to save
as `.github/dependabot.yml`. `Uncertain` and `Disabled` projects get none.

**Limits.** `exclude-paths`, `groups`, `ignore` and `allow` are not read, so
a rule that names a directory counts as covering it even if it excludes or
ignores everything there. Brace patterns are not expanded. A tree GitHub
truncates (over 100,000 entries) is audited as listed, with a note. Other
ecosystems (`pip`, `maven`, `cargo`, `docker-compose` and so on) are not
detected.

**Output and exit status.** The table lists one row per project, ecosystem
by ecosystem, with a note for anything not plainly covered, then the
suggested YAML, a summary and any errors as `! repo: reason`. `--list`
prints `REPOSITORY ECOSYSTEM DIRECTORY COVERAGE` lines and writes errors to
stderr. `--json` prints `{"repos": [...], "summary": {...}}`: each
repository with `repo`, `default_branch`, `config` (null when there is
none), `projects` (`ecosystem`, `directory`, `coverage`, `reason`,
`workspace_members`), `notes`, `suggestion` (`path`, `append`, `yaml`) and
`error` when it could not be audited; the summary counts `covered`,
`missing`, `uncertain`, `disabled` and `errors`. Exits 0 when every
repository was audited, gaps or not; 1 when one could not be read or its
config cannot be parsed (the others are still audited); 2 for usage errors
and 130 when interrupted.

## Scripting

A dry run never writes to GitHub, so `deps-handler dependabot` is safe to
schedule. With `--review` it still runs the agent, which costs what a
review costs, and caches its verdicts: a later `--apply` merges what a dry
run's review approved without asking the agent again. For
`deps-handler dependabot --apply` from cron or CI, the exit status is:

- `0`: every repository was processed and every write succeeded;
- `1`: a repository could not be processed, a merge or rebase request
  failed, or an agent review could not be done (the report says which).
  Failure to write the report also exits 1, in text, Markdown or JSON;
  writes to GitHub may still have succeeded.
  A read GitHub fails with a 500, 502, 503 or 504, a timeout, a connection
  closed or reset before it answered, or "Something went wrong" is tried
  once more before the repository counts as failed,
  as is one refused for a rate limit that lifts within two minutes (for
  GitHub's GraphQL limit, deps-handler asks GitHub when it resets, and does
  not wait when it cannot tell);
- `2`: the command line is wrong (an unknown command or flag, a missing
  argument, `--json` with `--markdown`, `--max-reviews` or `--review-parallel` without `--review`, a
  `--parallel` or `--review-parallel` below 1, an empty `--repo`, or one
  the config does not list or lists under several owners, an empty
  `--owner`, one written `owner/name`, or one no configured repo has), and
  nothing runs; all but the repo and owner names are checked before the
  config is read, so
  a mistake there is reported even when the config is missing;
- `130`: interrupted (Ctrl-C, `SIGTERM` or `SIGHUP`). A second Ctrl-C
  kills deps-handler at once, should the first not stop it.

Report commands default to bordered tables, except the compact `status` view.
`--table`, `--list` and `--json` select the table view, original layout or JSON respectively;
`--format table|list|json` selects the same modes. Conflicting selections
or an unknown format are usage errors (exit `2`), checked before config,
GitHub access or agent setup. Table cells wrap to the terminal width (140
columns when redirected), preserving long values and Unicode alignment.
The original output remains available even when piped by selecting `--list`.
`pr eval --list` continues to select case discovery; its original layout is
available through `--format list`. Save diagnosis plans with
`pr diagnose owner/repo#123 --list > repair.md`.

The default `dependabot` table prefixes status labels with plain-text glyphs:
`✓` for merged or would merge, `↻` for requested or would rebase, `…` for
wait, `?` for review, `·` for skip and `✗` for failed writes. Glyphs remain
visible without color. Compact titles use the single dependency's name,
`dependency-previous-version` and `dependency-version` from the parsed commit
metadata. The previous version is optional presentation metadata, not part of
the JSON schema or policy grading. Missing values and groups (including a
named group with one entry) keep the original title; versions are never
inferred from title text. Demo commits include this optional field, but real
Dependabot metadata may omit it.

For example, the billing section of `just try dependabot --open` is:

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

Equivalent findings share a line in their original order. Unknown-size holds,
failing checks, agent assessments and findings with individual details stay
separate. Each suggested command occupies its own indented line, with `suggest:` on the
finding line immediately above the suggestions. Any PR list and details follow
the suggestions. For example, `just try dependabot -r gateway` includes:

```text
    - branch protection requires an approving review, which deps-handler never gives — suggest:
      approve these PRs, or let Dependabot PRs merge without review
      PRs: #207
```

Distinct commands are retained when findings are grouped.
Commands beginning with `deps-handler` use `dh` when the executable's name is
`dh` (including the installed symlink); shell aliases expanded to
`deps-handler` cannot be detected.

The totals still count all findings before grouping. Apply runs add elapsed
time rounded to seconds and, when findings remain, a command to view them:

```text
4 repos (1 without open PRs hidden): 6 merged, 1 rebase requested, 5 skipped; 4 need attention
done in 4s · 4 need you: dh dependabot --open
```

The time varies by run. Dry runs retain any existing rerun guidance and end
with a line such as `elapsed 0s` for the offline demo. These presentation changes apply only to the Dependabot
table; `--list`, `--json` and `--markdown` keep their previous bytes and do
not include elapsed time.

`--json` prints `{"apply": bool, "results": [...]}` with one result per
repository: `repo`, `policy`, `config_files` (the policy files read
from GitHub, as in [Policy files in the repositories](#policy-files-in-the-repositories)), `permission`, `decisions` (one per PR, with
`action` `merge`, `rebase`, `review`, `wait` or `skip`, a `reason`,
`dependencies` (`name`, `version`, `type` and `group`, empty strings for
what Dependabot did not record, and `update_type`: `patch`, `minor`,
`major`, or `unknown` when it recorded no semver bump), `failed_checks`, and a
`verdict` with `approved`, `summary`, `concerns` and `error` when the agent
reviewed it, and a `hold` with `ecosystem`, `name`, `version`, `reason` and
`expires` when a [dependency hold](#dependency-holds) keeps it back),
`target` (the `--package` release, when a [targeted
merge](#targeted-merges) limited the run),
`findings` (`kind`, `summary`, `prs`, `details`,
`suggestions`), `events` (the writes made:
`merged`, `merge-failed`, `rebase-requested`, `rebase-failed`, each with the
PR's `url` and `grade`), `merge_method` (the one merges use; it and
`permission` are empty strings when the repository could not be read),
`warnings` (what went wrong without stopping the run), and `error`
when the repository could not be read (`interrupted` if the run was
stopped), or a failed review is no longer present in its latest decisions.

For an incompatible update, `suggestions` offers a copyable
`deps-handler pr diagnose owner/repo#123 --list > repair.md` command before any
Dependabot ignore commands. Terminal reports, Markdown and the App's health
issues show the same suggestions. Shared CI failures still direct fixes to
the affected base branch, and required reviews still call for human approval.

The text report of a repository that failed part way still lists
the writes made and warnings raised before it failed. Durations such as `policy.merge_without_checks_after` are written
as in the config (`"45m"`, `"0s"`), and give the value in effect: at least
`30m`, and `"0s"` where checks are not required. Lists are always arrays, never `null`. When stderr is a terminal,
a single animated status line shows the active repository or agent review,
completed repository count and elapsed time. Reviews waiting for an agent
slot are distinguished from running reviews. Counts advance as repositories
finish, even when the report is waiting for an earlier repository in config
order. This status line also accompanies JSON output, replacing the old
per-repository `done` lines; the JSON document is still written at the end.

`pr list` and `pr merge` show completed repository reads during discovery.
`pr handle`, `pr fix`, `pr rerun` and `pr eval` retain their permanent stderr
progress messages and animate the current activity while waiting on agents
or CI (`pr diagnose` shares the same display as `pr fix`). The line clears
before report output and on completion, error or interruption. Long activity
text is clipped to keep the status on one terminal line. Redirected stderr
has no animation or cursor controls, even with `CLICOLOR_FORCE`; stdout and
its table, list, Markdown and JSON formats are unchanged.

`deps-handler repos --json` prints `{"repos": [...], "agent": {...}}`: each
repository's `repo`, `policy` (as in `dependabot --json`) and `skip`, and the
agent's `use`, `timeout`, `claude` (`model`, `config_dir`,
`max_budget_usd`) and `codex` (`model`, `home`) as configured, with an
empty `model` for the agent's default.

`deps-handler verdicts --json` prints `{"verdicts": [...]}`: each verdict's
`update` (its cache key), `verdict` (`approved` or `rejected`),
`approved`, `agent`, `head_oid` (the reviewed commit), `reviewed_at`, `expires`, `summary` and `concerns`.

`deps-handler holds --json` prints `{"holds": [...]}`: each active hold's
`ecosystem`, `name`, `version`, `reason` and `expires`.

`dependabot --markdown` prints each repository's section as GitHub Markdown, as
an issue body or a GitHub Actions job summary would hold it: a heading,
the policy line, the files the policy came from, a table of PRs with
their status and reason, warnings, and the findings under "Needs
attention", with Dependabot commands as code to copy. Text that comes
from elsewhere, such as PR titles and reasons quoting GitHub or an
agent, is escaped: it cannot change the layout, and an `@` in it is
followed by a zero-width space so that it mentions no one. Only
`https://github.com/` URLs are linked. No summary line follows.

On a terminal the report is colored: green for merges, cyan for rebases,
yellow for waits and what needs attention, magenta for agent reviews, red
for failures and major bumps. `NO_COLOR=1` or `CLICOLOR=0` turns color off;
`CLICOLOR_FORCE=1` keeps it when the output is piped and wins over
`CLICOLOR=0`, but `NO_COLOR` always wins, as [no-color.org](https://no-color.org)
asks.

## Config

The config lives at `~/.config/deps-handler/config.yaml`, or under
`$XDG_CONFIG_HOME` when that is set; `-c` names another file.
`deps-handler init` writes the commented example there (or to the file
`-c` names) and never overwrites one that exists, unless `--force` moves
it aside first, to a `.bak` file named after the time. Its repos are
commented out, so no command runs until you list yours: until then each
says which file lists no repos. `--discover` fills them in instead with
every repository your `gh` login can write to that holds a Dependabot
config (`.github/dependabot.yml` or `.yaml` on its default branch),
leaving out archived repositories and forks; with `--owner`, only those
of the named owners. `--stdout` prints the config rather than write it.
See [`config.example.yaml`](../config.example.yaml). Defaults: squash,
patch and minor only, checks required, agent review allowed (it only runs
with `--review`), Claude as the agent. Every policy field under `defaults`
(`merge_method`, `max_update_type`, `require_checks`, `agent_review`,
`dependabot_commands`, `merge_without_checks_after`, `mode`) can be overridden per repo; the `agent`
settings apply to every repo.
`mode` is `merge` (the default) or `report`: a repo in report mode is
only reported on, as in a dry run, even by `dependabot --apply`, and its header
says `report only`.
When a repo does not allow the configured merge method, the first one it
allows (squash, merge, rebase) is used and the report header says so.

### Policy files in the repositories

A run reads two more files for each repo, both on the default branch:

- `deps-handler.yml` in the owner's `.github` repository (`acme/.github`),
  for every repo of that owner, read once per owner per run;
- `.github/deps-handler.yml` in the repo itself.

Each holds policy fields only, the ones `defaults` takes, and is checked
as strictly as the config. They are layered, each overriding the one
before: the built-in defaults, your `defaults`, the owner's file, the
repo's file, then your entry for the repo. A file that is missing, or in
a repository the token cannot see, is skipped. An empty file sets nothing.
A file that is invalid (an unknown field, a bad value or none, a second YAML
document, a recursive merge alias, a directory, a binary or a file too
large), or that cannot be read, fails that repo: nothing in it is judged
or written. The report
names the files used under the repo's header (`policy from ...`), and
`dependabot --json` lists them in `config_files`. `deps-handler repos` reads
nothing from GitHub and shows the policy from your config alone.

To leave a repo out without deleting it, give its entry `skip: true`:

```yaml
repos:
  - repo: acme/Mirror
    skip: true
```

An empty `skip:` value, `null` or `~` is rejected rather than treated as
`false`. Use an explicit boolean or omit the field to include the repository.

`deps-handler dependabot -r Mirror` still runs a skipped repo when you ask for it
by name, and `deps-handler dependabot --include-skipped` runs every repo, skipped
or not (with `--owner`, every repo of those owners). A bare name that more than one owner's repo shares (`-r docs` with
both `acme/docs` and `other/docs` listed) is an error; give `owner/name`.
So is an empty name (`-r ""`, `-r "Billing,"`), which a script's unset
variable would otherwise turn into a run of every repo; spaces around a
name are ignored. A run that would select no repos at all fails instead
of reporting nothing.

`deps-handler dependabot --owner acme` runs every configured repo of `acme` (the
owner is matched regardless of case; repeat the flag or separate owners
with commas for more). It leaves out the owner's repos set to `skip: true`,
as a run without filters does; add `-r Mirror` to run one of them too,
or `--include-skipped` to run them all.
`--owner` and `--repo` add up: `--owner acme -r other/docs` runs both. An
owner no configured repo has is an error, as is an empty one or one
written `owner/name`.

`deps-handler repos` takes `-r` and `--owner` as `dependabot` does, and lists the
repos they select, skipped ones included (its `SKIP` column says which).
Both flags complete the configured names in a shell that loads
`deps-handler completion` (bash, zsh, fish or PowerShell).

Repos are written `owner/name`. Owners use letters, digits and hyphens.
Enterprise managed owners can also have an underscore followed by a shortcode
of 3 to 8 letters or digits, as in `jane_acme/sample`. Repository names allow
letters, digits, `-`, `_` and `.`, with no `.git` suffix.
`merge_without_checks_after` set where `require_checks` is
false (in the same entry, or a repo setting it under defaults that turn
checks off) is an error, since it would do nothing; a repo that turns
checks off while the defaults set it simply does not use it, and its
resolved policy shows `0s`. An error in a repo entry gives its line in
the config. The config must be a single YAML document, an empty entry
under `repos` is an error rather than skipped, and
`claude.max_budget_usd` must be a finite number. `claude.config_dir` and
`codex.home` must be absolute or start with `~/`: a relative path would
depend on the directory deps-handler dependabots from, which under cron is rarely
the config's. A repo entry can borrow another's settings with a YAML merge
key, and the merged fields are checked like any other. Recursive merge
aliases are rejected:

```yaml
repos:
  - &strict {repo: acme/Billing, max_update_type: patch}
  - {<<: *strict, repo: acme/Payments}
```

## Explicit PR diagnosis and repair

`pr diagnose owner/repo#123` (or a github.com PR URL) always asks the selected
agent for a repair handoff, regardless of check outcome, author, update size
or whether the repository is configured. It reads a disposable checkout and
uses no cached merge verdict. It reports current check contexts and
separates GitHub facts from the agent's diagnosis. Superseded attempts are
omitted from the report and failure evidence. Only the latest check run
of an identified producer counts toward passing CI, as in `dependabot`; an unknown,
pending, incomplete, absent or all-skipped result is not passing. Currently
at most 100 contexts are read; a longer list is explicitly incomplete.
Failed-check evidence includes bounded annotations and log excerpts where
available. GitHub API access needs PR/check read access and, for Actions
logs, Actions read access. External check URLs are references only; they
are never fetched with GitHub credentials. Head or base movement during
analysis rejects the handoff as stale.

Verified failed Actions jobs also supply workflow artifacts to diagnosis and
fresh repair assessments. Collection runs once per workflow run, after matching
the check, job, run, repository and PR head. The attempt endpoint supplies its
time window: an artifact must identify that run and commit and have creation
and update timestamps within the completed attempt. Earlier or ambiguous
artifacts are excluded. The run is checked again after collection; changed or
unverifiable attempts discard their artifact excerpts. Artifacts belong to a
workflow run; GitHub's listing does not identify which job uploaded them.

Supported text is UTF-8 Playwright `error-context.md`, `.xml` and `.json` files
whose path or artifact name identifies tests/reports/results/JUnit/Playwright,
and `.log`/`.txt` files. Images (`png`, `jpg`, `jpeg`, `webp`) and trace ZIPs are
listed for manual inspection with a download command selecting the artifact
by ID. Their contents are not interpreted. No artifact is extracted to disk,
executed, or fetched by the agent. The authenticated API download follows only
HTTPS redirects to GitHub or Azure artifact storage, without credentials.
Signed storage URLs are omitted from reports and download errors.

Per evidence collection, limits are five workflow runs, twenty listed artifacts
per run, 24 MiB downloaded, 32 MiB declared expanded size, 200 inventoried files,
and 240,000 bytes of text excerpts. Each archive is limited to 8 MiB compressed,
16 MiB declared expanded size and 200 entries; each text excerpt to 80,000
bytes. Metadata responses are limited to 1 MiB, names to 256 bytes and entry
paths to 1,024 bytes. Unsafe paths, symlinks, duplicate entries and malformed
archives are rejected. Truncation, exhausted budgets, expired or inaccessible
artifacts and unsupported contents remain evidence gaps; they never establish
that a failing check passed or authorize a code repair.

Markdown's "Artifact evidence" and JSON's `artifact_evidence` retain run ID,
attempt, head SHA, artifact ID/name/URL/size/expiry, download command, file paths,
text excerpts and collection errors. Missing collections are empty arrays.
Artifact gaps are also added to remaining work independently of the agent's
answer. Artifact text is treated as untrusted input and uses the same token
redaction and control-character filtering as agent output. A matching saved
repair plan reuses the Markdown excerpts without another artifact download;
stale plans and later repair attempts refresh them with other failure evidence.

Each failure gets a recommendation under `analysis.recommendations` in JSON
and "Recommended actions" in Markdown. Entries contain `subject` (the check
name or other problem), `action`, `reason` (supporting evidence) and `next_step`.
The actions are `code_repair` for an evidenced code or workflow change,
`rerun_candidate` for a suspected transient failure, `human_action` for account,
service or manual merge work, and `insufficient_evidence` when no supported
action can be identified. Unclassified failed or unknown checks remain explicit
evidence gaps. Missing or incomplete checks never establish a code repair.
Mixed cases preserve separate actions for each problem. Recommendations are
agent interpretations, not proof of cause or permission to run their suggested
commands. CI reruns, account changes and other external actions are never
performed automatically.

Failed Actions checks are also matched through GitHub's job and workflow-run
APIs. Verified metadata appears as `job_id`, `run_id` and `run_attempt` on the
diagnosis snapshot's checks and in the agent's evidence. A job ID is not assumed
to equal its check run ID. Missing metadata remains an evidence gap and does
not prevent other diagnosis. A uniquely named `rerun_candidate` with verified
metadata gets a preview command under `rerun_commands` and "Suggested CI
reruns" in Markdown. Commands include `--job`, `--head` and `--attempt`.
Duplicate names, changed checks and unidentified jobs get no automatic command.

A completed diagnosis includes an optional `repair_command` in JSON and a
"Next step" section in Markdown when `pr fix` can attempt a repair: the PR
must have at least one supported code repair, meet its write prerequisites
and, at the final read, have checks that
are not confirmed passing or need a base-branch repair. A passing PR blocked
only by reviews, draft status or other merge gates gets no repair command.
The command pins the selected PR, uses `--plan repair.md`, and preserves a
Claude or Codex diagnosis's agent choice. API diagnoses suggest `--agent codex`
because the API backend cannot repair; users can choose Claude instead.
Save the Markdown report and review its steps before running the command,
replacing `repair.md` with the actual saved path. Suggestions alone never
start a repair or authorize writes. A failed or stale diagnosis has no repair
command. The suggested command prepares the repair locally unless `--push`
is added. A prepared repair prints a separate publication continuation.

`pr list` reads all open PRs across repositories accessible to the GitHub
account, independently of the configured Dependabot repositories. It includes
drafts and Dependabot PRs. `--owner` accepts one owner; repeated `--repo`
values select repository names or owner/name references. Together they narrow
the result to repositories matching both filters. Repository and PR listings
are paginated; incomplete listings fail without printing partial results.
Repository reads run with at most 10 in flight, using the Dependabot default.
The first error cancels outstanding reads; workers finish before the command
returns. Results remain sorted by creation time, case-insensitive repository
name and PR number. Table, list and JSON output are available. On a terminal,
the PR cell is an OSC 8 link and the URL column is omitted; redirected output
keeps the URL column, including when color is forced. The table uses `AGE`
(`3d`, `5w`) and a dim `draft` suffix on the title. `--list` keeps its original
`DRAFT`, `CREATED` and `URL` columns; JSON fields are unchanged.

The `pr merge` table uses the same PR links and shared status glyphs for
`would_merge` (✓), `merged` (✓) and `skipped` (·). `blocked` and `error`
remain unchanged because they do not map directly to Dependabot's actions.
List and JSON status labels are unchanged; merge discovery and writes remain
serial.

`pr fix` explicitly authorizes local repair work for the selected PR, including
non-bot PRs. It requires write permission, an open PR and an existing head
branch, and refuses a repair targeting the PR's base branch. It uses fresh
checkouts separate from review caches. The agent may edit files and run
commands; the parent process commits locally. Only `--push` authorizes the
parent to publish commits to the PR branch and verify GitHub CI.

Before each editing task, a read-only agent task assesses repairability. If
no code repair is supported, `fix` exits 1 and reports the actions without
starting an editing task, committing or pushing on that attempt. This includes
billing failures, rerun candidates and cases needing more evidence. Mixed cases
allow supported code work while preserving the unresolved external actions in
the final report. Both tasks use the same collected evidence; assessment does
not cause another log download. Agent responses are checked for required fields,
known actions, non-empty recommendation text and ambiguous JSON before they can
start editing or committing. Each task has its own agent timeout and budget.

Without `--push`, preparation stops after one repair task and local commit.
It retains the checkout on success, reports local validation results and a
Git diff summary, and prints a continuation with `--push --working-directory`.
JSON sets `prepared: true`, records local commit heads in `local_commits`,
and exposes `diff_stat` and `publish_command`. `commits` records only pushed
commit heads. `checks_passing` is false for a prepared local repair: the checks
in `snapshot` describe the older remote PR head, not the local commit. A local
commit can be prepared even if the agent reports validation gaps; preparation
success does not confirm passing tests or resolved merge conflicts. Review
the validation results and remaining work before publication. The continuation
assesses the local code again and edits only when a code repair is supported.
An ahead checkout assessed as complete, with no outstanding recommended actions,
can be committed or published using its existing commits after read-only inspection,
without an editing task. The report explicitly records that local validation
commands were not run in this case; `--push` still verifies GitHub CI for the
published commits. Older remote CI does not invent failures in that local code.

The agent is instructed to leave HEAD unchanged, keep changes focused and preserve tests and checks. Codex uses its
`workspace-write` sandbox; Claude enables file editing and Bash with its
restricted customization settings. Repository tests run with the permissions
of that agent. GitHub token environment variables are removed from the agent,
and only parent Git network commands receive the fetch/push token.

`pr fix --plan repair.md` reuses a saved diagnosis or user-edited Markdown
handoff as the primary repair instructions. It infers the target from the
report preamble (`# owner/repo#number: ...` or `PR: URL`) when the PR argument
is omitted. An explicit target must match any recorded target, and conflicting
preamble metadata is rejected before contacting GitHub or starting an agent.
Free-form Markdown is accepted with an explicit target. The input must be a
regular, non-empty UTF-8 text file without NUL bytes, at most 1 MiB. Its full
contents are preserved and passed to the repair agent; the command never
rewrites the plan. The report records its path as `plan_source` in JSON.

A plan does not replace live PR, permissions or CI checks. If the recorded
head, base commit or base branch has moved, the command reports the stale
evidence and asks the agent to adapt the saved steps using current code and
fresh failure evidence. Plans without complete commit metadata also get fresh
evidence. Otherwise the first attempt uses the saved diagnosis
without fetching a new description, diff or failure logs. Later attempts
refresh that evidence while retaining the plan. The read-only assessment uses
the saved instructions as its primary handoff to check repairability; it does
not regenerate the plan. The editing task implements and validates supported
code work from the plan. Saved text cannot authorize actions outside the existing
repair scope.

Before committing locally or publishing, the command rechecks head, head
repository, branch, base commit, base branch and permissions. It requires local HEAD to remain the
original PR commit (or the validated ahead local commit) and makes a descendant
commit. With `--push`, publication uses a lease pinned to the original remote
head. A fork repair pushes to the fork's head branch and also requires push
access there; inability to push fails and retains edits.
The base is fetched with history so the agent can resolve merge conflicts
without committing. A mismatch reports exactly which head commit, head
repository/branch, base commit/branch or PR state changed, with its old
and new values. It does not approve or merge PRs or modify protection.

With `--working-directory DIRECTORY`, the repair uses an existing repository
root directly rather than making a temporary clone. It supports normal
checkouts and linked Git worktrees. The checkout must identify the
selected PR's head commit or a descendant containing committed local work,
have no staged, unstaged or untracked changes, and have no merge, rebase,
cherry-pick or revert in progress. It refuses the local
base branch; a non-base branch or detached HEAD is required. It takes a repair
lock, never resets/cleans or changes branches, and preserves ignored dependency
and build caches. The agent receives this exact canonical working directory.
Commits advance the current local branch or detached HEAD, and the normal
head-pinned publication checks and lease still apply. A branch switch during
the task stops publication. Existing remote URLs and origin tracking refs are
preserved; base history is fetched from the selected PR repository into a
separate ref private to the worktree. The directory is never deleted, on
success or failure. Network restrictions of the selected agent are unchanged.
A temporary checkout remains the default when the flag is omitted.

For a local HEAD ahead of the remote PR, the command fetches the PR head into
a private worktree ref, verifies it still matches the GitHub snapshot and
checks that it is an ancestor of local HEAD. Diverged histories are rejected
without checking out, rebasing or rewriting anything. Local HEAD before the
agent runs is recorded as `starting_head_oid` in the result and supplied to
the model separately from the remote head and its CI evidence. The model is
asked to preserve existing commits, inspect which fixes are already done,
and validate the local code before adding further edits.

Publication pins local HEAD to that starting commit and pins the remote push
lease to the original PR head. New file edits produce a child of the user's
commit. If no further edits are needed, an ahead local HEAD is pushed directly;
no empty commit is created. The new published head must descend from the
original remote PR commit in both cases. Concurrent remote pushes, branch
switches and agent changes to HEAD still stop publication. Older remote CI
cannot establish that unpublished local commits passed: an ahead checkout
runs the repair/validation task even when old CI passed or is pending.
With `--push`, it then waits for CI on the published local code. A base-branch
checkout is rejected before waiting or editing; changes committed on main must
be brought onto the PR branch explicitly.

With `--push`, CI is polled for the exact pushed head, allowing brief API
propagation of the old head after a push. Passing checks are observed twice to allow newly queued
jobs to appear. Missing, pending or all-skipped checks
wait until `--wait-timeout` (15 minutes by default). Failed checks trigger a
new repair, up to `--max-attempts` (3 by default). A changed PR stops the loop.
No agent approval is treated as proof of passing tests: GitHub observations
set `checks_passing`. This describes the observed checks, not a promise that
no more jobs will be scheduled. Remaining manual merge gates are reported
separately. Every agent invocation is bounded by `agent.timeout`, defaulting
to 15 minutes. A failure retains the checkout and reports its path. Successful
diagnoses and `--push` operations remove their temporary checkouts.
Local preparations retain theirs for inspection. There is no automatic rollback
of commits already pushed by earlier attempts.

A successful diagnosis exits 0 even with blockers. Without `--push`, a repair
exits 0 when prepared locally or no code repair is needed. With `--push`, exit 0
confirms passing CI with code merge conflicts resolved, including an already
passing PR. Preparation, repair or CI confirmation failures exit 1. Both
commands support `--json`, report operational errors there, use 2 for invalid
arguments and 130 for interruption. The `dependabot` command keeps its authorship policy:
a PR with published repair commits fails its Dependabot-only authorship gate
and must be merged manually. The GitHub App does not run repairs. The demo build simulates general PR
repairs through `pr handle` with an offline client, workspace and canned
agent answers; `pr diagnose` and `pr fix` remain unavailable. See the
[offline demo](../README.md#try-it-without-your-repositories).

## Diagnosis evaluation

`pr eval` replays four embedded real-world cases through the production PR
diagnosis service with a selected agent. Snapshots, base checks, bounded logs,
artifacts and selected source files are frozen; replay does not read GitHub
state. Expected answers are withheld from the agent. Grading uses its original
answer, before the service adds uncertainty recommendations for omitted checks.
Live evaluations are opt-in and may incur the configured backend's normal costs.
They do not edit repositories or perform external PR actions. See the
[evaluation guide](diagnosis-evaluation.md) for scores, limits and exit codes.

## Explicit CI reruns

`pr rerun owner/repo#123` previews failed GitHub Actions jobs on an open PR's
current head. It needs no AI agent, checkout or config file. An explicit
`--apply` requests one rerun per selected workflow run, serially, and watches
its new attempt. The default selects all failed jobs in each eligible run;
`--job ID` selects one Actions job instead. GitHub reruns dependent jobs too.
The command does not assess whether rerunning is appropriate or resolve human
blockers. Neither `pr diagnose` nor `pr fix` invokes it automatically.

Job URLs must identify github.com and the selected repository. The API must
confirm the job ID, check ID, name, head SHA, run ID, current attempt, completed
failure and workflow/suite/event identities. A complete check list is required.
External checks are reported without rerunning; an identified Actions job
that cannot be verified stops selection before any writes. `--job` must identify
a current failed job. An active run or a job from an older attempt is rejected.
Previewing permits read-only repository access; applying requires repository
write permission and Actions write access.

Immediately before every request, the PR and selected jobs are read again.
Head/branch changes, revoked access or changed attempts stop the operation.
`--head SHA` rejects a command from a diagnosis of another head. `--attempt N`
requires `--job` and rejects a job whose workflow has since been retried. GitHub
has no conditional rerun endpoint, so these checks cannot eliminate a change
between the final read and the request. POSTs are sent once and never retried
automatically; an unconfirmed response may already have scheduled CI and calls
for inspection in Actions before retrying.

Observation waits for exactly the previous attempt plus one, retaining its
number, status and conclusion. Old completed attempts never establish success;
a later unexpected attempt stops observation rather than attributing somebody
else's rerun to this request. Head movement, read errors, failed conclusions
and a per-workflow `--wait-timeout` (15 minutes by default) stop observation.
A new attempt must complete successfully, and a fresh complete PR snapshot must
also confirm passing checks. A final wait, also bounded by `--wait-timeout`,
allows pending checks and the selected jobs' old failures to propagate into
the PR check rollup. Completed reruns are checked again during this wait;
a different attempt cannot borrow the earlier attempt's green result.
Remaining merge gates are reported independently.
Reruns never merge, edit code or push commits, and passing a rerun does not
prove that the original failure was flaky.

Tables, Markdown (`--list`) and `--json` distinguish previews, attempted requests, confirmed
requests and observed attempts. JSON contains `snapshot`, `apply`, `runs`,
`warnings`, `blockers`, `checks_passing` and optional `error`. Each run records
its `run_id`, optional selected `job_id`, verified `jobs`, `previous_attempt`,
`observed_attempt`, `request_attempted`, `requested`, status/conclusion and any
error. Preview success exits 0 even with no eligible jobs; applying with no
eligible jobs exits 1. Apply success exits 0 only after verification; failures
exit 1, invalid arguments exit 2 and interruption exits 130. A failure preserves
the report of earlier requests and leaves later runs untouched. The demo build
rejects this command before creating a GitHub client.
