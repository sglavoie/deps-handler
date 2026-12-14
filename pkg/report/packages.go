package report

import (
	"cmp"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/sglavoie/deps-handler/pkg/dependabot"
	"github.com/sglavoie/deps-handler/pkg/drift"
	"github.com/sglavoie/deps-handler/pkg/policy"
	"github.com/sglavoie/deps-handler/pkg/runner"
)

// packageUpdate is one proposed version transition of one package: the
// pending PRs, across repositories, that update it from one version to
// another.
type packageUpdate struct {
	ecosystem, name, from, to string
	prs                       []packagePR
}

// packagePR is one pending PR as the package views show it.
type packagePR struct {
	repo     string
	d        policy.Decision
	category string
	// updates is how many distinct updates the PR proposes; above 1, its
	// outcome is shared with the other updates.
	updates int
	group   string
	// incomplete is true when a commit of the PR has no dependency
	// metadata: it may change more than its metadata lists.
	incomplete bool
}

// dependabotEcosystems maps the directory Dependabot names in its branches,
// as in dependabot/npm_and_yarn/typescript-5.8.0, to the package URL type
// drift uses. Directories not listed are kept as given.
var dependabotEcosystems = map[string]string{
	"npm_and_yarn":   "npm",
	"bun":            "npm",
	"github_actions": "githubactions",
	"go_modules":     "golang",
	"pip":            "pypi",
	"uv":             "pypi",
	"bundler":        "gem",
	"gradle":         "maven",
	"docker_compose": "docker",
}

// branchEcosystem is the ecosystem a Dependabot head branch names, or ""
// when the branch does not follow the default dependabot/<ecosystem>/
// layout, as with a custom separator.
func branchEcosystem(ref string) string {
	rest, ok := strings.CutPrefix(ref, "dependabot/")
	if !ok {
		return ""
	}
	dir, _, ok := strings.Cut(rest, "/")
	if !ok || dir == "" {
		return ""
	}
	if eco, ok := dependabotEcosystems[dir]; ok {
		return eco
	}
	return strings.ToLower(dir)
}

// groupByPackage sorts the pending PRs of the repositories read into the
// updates they propose, the most widely failing first. A PR counts once per
// update, however often its commits list it; a PR without dependency
// metadata is returned apart, never matched by its title.
func groupByPackage(results []runner.RepoResult) (updates []*packageUpdate, unclassified []packagePR) {
	index := map[string]*packageUpdate{}
	for _, r := range results {
		// Never group decisions left stale by a failed read.
		if r.Error != "" {
			continue
		}
		for _, d := range pending(r) {
			p := packagePR{repo: r.Repo, d: d, category: overviewCategory(r, d)}
			eco := ""
			if d.PR != nil {
				eco = branchEcosystem(d.PR.HeadRef)
				for _, c := range d.PR.Commits {
					p.incomplete = p.incomplete || len(dependabot.ParseCommitMessage(c.Message)) == 0
				}
			}
			var keys []string
			var deps []dependabot.Dependency
			for _, dep := range d.Dependencies {
				k := strings.Join([]string{eco, strings.ToLower(dep.Name), dep.PreviousVersion, dep.Version}, "\x00")
				if !slices.Contains(keys, k) {
					keys, deps = append(keys, k), append(deps, dep)
				}
				if p.group == "" {
					p.group = dep.Group
				}
			}
			if len(keys) == 0 {
				unclassified = append(unclassified, p)
				continue
			}
			p.updates = len(keys)
			for i, k := range keys {
				u := index[k]
				if u == nil {
					u = &packageUpdate{ecosystem: eco, name: deps[i].Name, from: deps[i].PreviousVersion, to: deps[i].Version}
					index[k] = u
					updates = append(updates, u)
				}
				u.prs = append(u.prs, p)
			}
		}
	}
	for _, u := range updates {
		slices.SortStableFunc(u.prs, func(a, b packagePR) int { return cmp.Compare(categoryRank(a.category), categoryRank(b.category)) })
	}
	slices.SortStableFunc(updates, func(a, b *packageUpdate) int {
		return cmp.Or(
			-cmp.Compare(a.repos(categoryFailing), b.repos(categoryFailing)),
			-cmp.Compare(a.repos(""), b.repos("")),
			cmp.Compare(strings.ToLower(a.name), strings.ToLower(b.name)),
			cmp.Compare(a.ecosystem, b.ecosystem),
			cmp.Compare(a.from, b.from),
			cmp.Compare(a.to, b.to),
		)
	})
	return updates, unclassified
}

func categoryRank(c string) int {
	return slices.Index([]string{categoryFailing, categoryHeld, categoryWaiting, categoryMerge}, c)
}

// repos counts the distinct repositories with a PR of u in category, or in
// any category for "".
func (u *packageUpdate) repos(category string) int {
	var seen []string
	for _, p := range u.prs {
		if (category == "" || p.category == category) && !slices.Contains(seen, p.repo) {
			seen = append(seen, p.repo)
		}
	}
	return len(seen)
}

func (u *packageUpdate) count(category string) int {
	n := 0
	for _, p := range u.prs {
		if p.category == category {
			n++
		}
	}
	return n
}

// selector is what --package takes to name u alone.
func (u *packageUpdate) selector() string {
	if u.ecosystem == "" {
		return u.name
	}
	return u.ecosystem + ":" + u.name
}

// matches reports whether u is the package a --package value names: a bare
// name, or ecosystem:name. A name holding a colon, as Maven's do, matches
// whole too.
func (u *packageUpdate) matches(want string) bool {
	if strings.EqualFold(want, u.name) {
		return true
	}
	eco, name, ok := strings.Cut(want, ":")
	return ok && u.ecosystem != "" && drift.Ecosystem(eco) == u.ecosystem && strings.EqualFold(strings.TrimSpace(name), u.name)
}

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// version shows v, a commit as its short hash and a missing one as "?".
func version(v string) string {
	switch {
	case v == "":
		return "?"
	case fullSHA.MatchString(v):
		return v[:7]
	}
	return v
}

func (u *packageUpdate) transition() string { return version(u.from) + " → " + version(u.to) }

func orUnknown(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

// PackageOverview is the status view grouped by proposed update: one row
// per package version transition, counting its PRs in the four status
// buckets and the distinct repositories apart. next gives the command that
// shows one package in detail.
func PackageOverview(w io.Writer, results []runner.RepoResult, next func(pkg string) string) error {
	updates, unclassified := groupByPackage(results)
	out := &errorWriter{w: w}
	if len(updates) > 0 {
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "PACKAGE\tECOSYSTEM\tUPDATE\tREPOS\tPRS\tWOULD MERGE\tWAITING\tHELD\tFAILING")
		for _, u := range updates {
			failing := fmt.Sprint(u.count(categoryFailing))
			if n := u.repos(categoryFailing); n > 0 {
				failing += " in " + plural(n, "repo")
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%s\n", Plain(u.name), Plain(orUnknown(u.ecosystem)), Plain(u.transition()),
				u.repos(""), len(u.prs), u.count(categoryMerge), u.count(categoryWaiting), u.count(categoryHeld), failing)
		}
		tw.Flush()
	} else {
		fmt.Fprintln(out, "no open Dependabot PRs with dependency metadata")
	}
	var lines []string
	for _, u := range updates {
		if n := u.repos(categoryFailing); n > 1 {
			lines = append(lines, fmt.Sprintf("failing in %d repos: %s %s", n, u.selector(), u.transition()))
		}
	}
	lines = append(lines, uncertaintyNotes(updates)...)
	for _, p := range unclassified {
		lines = append(lines, fmt.Sprintf("not grouped: %s#%d has no dependency metadata (%s)", p.repo, p.d.Number, p.category))
	}
	lines = append(lines, repoProblems(results)...)
	if len(updates) > 0 {
		lines = append(lines, "next: "+next(updates[0].selector()))
		fmt.Fprintln(out)
	}
	writeLines(out, lines)
	return out.err
}

// PackageDetail shows each version transition of the packages named, one
// block each, with every PR, its status and what it shares with others.
// diagnose gives the command that diagnoses one PR.
func PackageDetail(w io.Writer, results []runner.RepoResult, packages []string, diagnose func(repo string, number int) string) error {
	updates, unclassified := groupByPackage(results)
	out := &errorWriter{w: w}
	var first *packagePR
	var shown []*packageUpdate
	for _, u := range updates {
		if !slices.ContainsFunc(packages, u.matches) {
			continue
		}
		if len(shown) > 0 {
			fmt.Fprintln(out)
		}
		shown = append(shown, u)
		fmt.Fprintln(out, Plain(fmt.Sprintf("%s (%s)  %s  ·  %s in %s", u.name, orUnknown(u.ecosystem), u.transition(), plural(len(u.prs), "PR"), plural(u.repos(""), "repo"))))
		var rows strings.Builder
		tw := tabwriter.NewWriter(&rows, 0, 0, 2, ' ', 0)
		checkRepos := map[string][]string{}
		for i, p := range u.prs {
			detail := p.d.Reason
			switch p.category {
			case categoryFailing:
				detail = strings.Join(p.d.FailedChecks, ", ")
				for _, c := range p.d.FailedChecks {
					if !slices.Contains(checkRepos[c], p.repo) {
						checkRepos[c] = append(checkRepos[c], p.repo)
					}
				}
				if first == nil {
					first = &u.prs[i]
				}
			case categoryMerge:
				detail = ""
			}
			var notes []string
			if p.updates > 1 {
				shared := "shared with " + plural(p.updates-1, "other update")
				if p.group != "" {
					shared += " in group " + p.group
				}
				notes = append(notes, shared)
			}
			if p.incomplete {
				notes = append(notes, "a commit has no dependency metadata")
			}
			if len(notes) > 0 {
				detail = strings.TrimPrefix(detail+" · "+strings.Join(notes, " · "), " · ")
			}
			fmt.Fprintf(tw, "  %s#%d\t%s\t%s\n", Plain(p.repo), p.d.Number, p.category, Plain(detail))
		}
		tw.Flush()
		for _, row := range strings.Split(strings.TrimSuffix(rows.String(), "\n"), "\n") {
			// No padding after a PR that would merge, which has no detail.
			fmt.Fprintln(out, strings.TrimRight(row, " "))
		}
		var shared []string
		for c, repos := range checkRepos {
			if len(repos) > 1 {
				shared = append(shared, c)
			}
		}
		slices.SortFunc(shared, func(a, b string) int {
			return cmp.Or(-cmp.Compare(len(checkRepos[a]), len(checkRepos[b])), cmp.Compare(a, b))
		})
		for _, c := range shared {
			fmt.Fprintln(out, Plain(fmt.Sprintf("  shared failing check in %d repos: %s", len(checkRepos[c]), c)))
		}
	}
	var lines []string
	if len(shown) == 0 {
		lines = append(lines, "no open Dependabot PRs update "+strings.Join(packages, ", ")+" in the repos read")
	}
	lines = append(lines, uncertaintyNotes(shown)...)
	for _, p := range unclassified {
		lines = append(lines, fmt.Sprintf("not grouped: %s#%d has no dependency metadata (%s): %s", p.repo, p.d.Number, p.category, p.d.Title))
	}
	lines = append(lines, repoProblems(results)...)
	if first != nil {
		lines = append(lines, "a shared check name is a clue, not a cause; diagnose one: "+diagnose(first.repo, first.d.Number))
	}
	if len(shown) > 0 && len(lines) > 0 {
		fmt.Fprintln(out)
	}
	writeLines(out, lines)
	return out.err
}

// uncertaintyNotes explains the "?" the views show.
func uncertaintyNotes(updates []*packageUpdate) []string {
	var eco, from bool
	for _, u := range updates {
		eco = eco || u.ecosystem == ""
		from = from || u.from == "" || u.to == ""
	}
	var lines []string
	if eco {
		lines = append(lines, "ecosystem ?: the PR branch names none; those updates are kept apart from known ecosystems")
	}
	if from {
		lines = append(lines, "version ?: Dependabot's metadata gives none; those updates are kept apart from known versions")
	}
	return lines
}

// repoProblems lists the repositories that could not be read, and the
// warnings of the others, as the overview does.
func repoProblems(results []runner.RepoResult) []string {
	var lines []string
	failed := 0
	for _, r := range results {
		if r.Error != "" {
			failed++
			lines = append(lines, r.Repo+": error: "+r.Error)
		}
		if len(r.Warnings) > 0 {
			lines = append(lines, r.Repo+": warning: "+strings.Join(r.Warnings, "; "))
		}
	}
	if failed > 0 {
		lines = append(lines, plural(failed, "repo")+" failed; their PRs are not counted")
	}
	return lines
}

func writeLines(w io.Writer, lines []string) {
	for _, l := range lines {
		fmt.Fprintln(w, Plain(l))
	}
}
