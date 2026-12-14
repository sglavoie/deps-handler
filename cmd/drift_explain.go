package cmd

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/sglavoie/deps-handler/pkg/drift"
	"github.com/sglavoie/deps-handler/pkg/github"
	"github.com/sglavoie/deps-handler/pkg/report"
)

// driftExplained is what --explain found: one row per repository using
// each package, aligned with the packages found, and the evidence read
// of each repository behind.
type driftExplained struct {
	rows  [][]drift.Explanation
	repos []string
	read  map[string]*drift.Evidence
}

func (x *driftExplained) evidence(repo string) *drift.Evidence {
	if x == nil {
		return nil
	}
	return x.read[repo]
}

// failures are the reads that failed, one line each, in repository order.
func (x *driftExplained) failures() []string {
	var out []string
	for _, r := range x.repos {
		ev := x.read[r]
		if ev.PRsErr != nil {
			out = append(out, fmt.Sprintf("%s: open Dependabot PRs not read: %s", r, strings.TrimPrefix(ev.PRsErr.Error(), r+": ")))
		}
		if ev.ConfigErr != nil {
			out = append(out, fmt.Sprintf("%s: Dependabot config not read: %s", r, strings.TrimPrefix(ev.ConfigErr.Error(), r+": ")))
		}
	}
	return out
}

// explainDrift explains every repository behind on a package found. Each
// repository is read once, whatever the number of packages: its open
// Dependabot PRs, then, only when a package has no PR, its tree, config,
// workspace definitions and the manifests that say which project uses
// the package.
func explainDrift(ctx context.Context, found []drift.Package, status *report.Status) *driftExplained {
	x := &driftExplained{rows: make([][]drift.Explanation, len(found)), read: map[string]*drift.Evidence{}}
	behind := map[string][]int{}
	for i, p := range found {
		for _, r := range p.RepoOrder() {
			if p.UpToDate(r) {
				continue
			}
			if _, ok := behind[r]; !ok {
				x.repos = append(x.repos, r)
			}
			behind[r] = append(behind[r], i)
		}
	}
	explained := map[string]map[int]drift.Explanation{}
	if len(x.repos) > 0 {
		status.Set("connecting to GitHub")
		prs, prsErr := newClient()
		trees, treesErr := newCoverageClient()
		var (
			mu      sync.Mutex
			done    int
			workers sync.WaitGroup
		)
		progress := func() {
			status.Set(fmt.Sprintf("reading Dependabot PRs and configs · %d/%d repos", done, len(x.repos)))
		}
		progress()
		jobs := make(chan string)
		for range min(coverageParallel, len(x.repos)) {
			workers.Go(func() {
				for r := range jobs {
					ev := gatherEvidence(ctx, r, prs, prsErr, trees, treesErr, found, behind[r])
					rows := map[int]drift.Explanation{}
					for _, i := range behind[r] {
						rows[i] = drift.Explain(found[i], r, ev)
					}
					mu.Lock()
					x.read[r], explained[r] = ev, rows
					done++
					progress()
					mu.Unlock()
				}
			})
		}
		for _, r := range x.repos {
			if ctx.Err() != nil {
				break
			}
			jobs <- r
		}
		close(jobs)
		workers.Wait()
	}
	for i, p := range found {
		for _, r := range p.RepoOrder() {
			e, ok := explained[r][i]
			if !ok {
				e = drift.Explain(p, r, x.read[r])
			}
			x.rows[i] = append(x.rows[i], e)
		}
	}
	// A repository left unread by an interruption has no evidence.
	x.repos = slices.DeleteFunc(x.repos, func(r string) bool { return x.read[r] == nil })
	return x
}

// gatherEvidence reads what explaining packages (the indexes of found)
// in repo takes, failed reads kept as errors.
func gatherEvidence(ctx context.Context, repo string, prs github.Client, prsErr error, trees github.CoverageClient, treesErr error, found []drift.Package, packages []int) *drift.Evidence {
	ev := &drift.Evidence{Now: time.Now(), PRsErr: prsErr}
	owner, name, err := github.ParseRepository(repo)
	if err != nil {
		ev.PRsErr, ev.ConfigErr = err, err
		return ev
	}
	if prsErr == nil {
		r, err := github.Again(ctx, 3*time.Second, nil, func() (*github.Repo, error) { return prs.FetchRepo(ctx, owner, name) })
		if err != nil {
			ev.PRsErr = err
		} else {
			ev.PRs, ev.PRsUnread = r.PullRequests, max(0, r.OpenPRCount-r.SearchCount)
			if !r.FetchedAt.IsZero() {
				ev.Now = r.FetchedAt
			}
		}
	}
	if !slices.ContainsFunc(packages, func(i int) bool { return drift.NeedsConfig(found[i], ev) }) {
		return ev
	}
	if treesErr != nil {
		ev.ConfigErr = treesErr
		return ev
	}
	a := repoAudit{Repo: repo}
	auditRepo(ctx, trees, &a)
	if a.Err != nil {
		ev.ConfigErr = a.Err
		return ev
	}
	ev.Coverage, ev.ConfigPath = &a.Result, a.Config
	files := map[string][]byte{}
	ev.Read = func(path string) ([]byte, error) {
		if text, ok := files[path]; ok {
			return text, nil
		}
		text, err := github.Again(ctx, 3*time.Second, nil, func() ([]byte, error) { return trees.FileText(ctx, owner, name, path) })
		if err == nil {
			files[path] = text
		}
		return text, err
	}
	return ev
}

func explainVersions(e drift.Explanation) string {
	vs := make([]string, len(e.Versions))
	for i, v := range e.Versions {
		vs[i] = displayVersion(v)
	}
	return strings.Join(vs, ", ")
}

// driftExplainTable shows, for each package named, every repository using
// it with its reason; without --package, one table of the repositories
// behind across the packages found.
func driftExplainTable(w io.Writer, reads []sbomRead, found []drift.Package, x *driftExplained, named bool, repoCount int, next string) error {
	counts := map[drift.Kind]int{}
	var rows [][]report.TableCell
	for i, p := range found {
		var pkgRows [][]report.TableCell
		for _, e := range x.rows[i] {
			if e.Kind != drift.KindNewest {
				counts[e.Kind]++
			}
			if named {
				pkgRows = append(pkgRows, []report.TableCell{{Text: e.Repo}, {Text: explainVersions(e)}, {Text: e.Reason}})
			} else if e.Kind != drift.KindNewest {
				rows = append(rows, []report.TableCell{
					{Text: p.Name, DimSuffix: " " + p.Ecosystem}, {Text: e.Repo}, {Text: explainVersions(e)},
					{Text: orDash(displayVersion(p.Newest))}, {Text: e.Reason},
				})
			}
		}
		if !named {
			continue
		}
		if i > 0 {
			if _, err := fmt.Fprintln(w); err != nil {
				return err
			}
		}
		head := fmt.Sprintf("%s (%s)", p.Name, p.Ecosystem)
		if p.Newest != "" && p.Level != drift.Aligned {
			head += fmt.Sprintf(" · newest %s · %s drift", displayVersion(p.Newest), p.Level)
		}
		if _, err := fmt.Fprintln(w, report.Plain(head)); err != nil {
			return err
		}
		if err := report.TableCells(w, []string{"REPOSITORY", "VERSION", "REASON"}, pkgRows); err != nil {
			return err
		}
	}
	switch {
	case len(found) == 0:
		if _, err := fmt.Fprintln(w, "no matching packages in the repos read"); err != nil {
			return err
		}
	case !named && len(rows) == 0:
		if _, err := fmt.Fprintln(w, "every repo uses the newest version of the packages shown"); err != nil {
			return err
		}
	case !named:
		if err := report.TableCells(w, []string{"PACKAGE", "REPOSITORY", "VERSION", "NEWEST", "REASON"}, rows); err != nil {
			return err
		}
	}

	lines := driftFooter(reads, found, repoCount, next, "explain one package: ")
	if total := sumCounts(counts); total > 0 {
		var parts []string
		for _, k := range []drift.Kind{drift.KindOpenPR, drift.KindIgnored, drift.KindNotAllowed, drift.KindDisabled, drift.KindNoRule, drift.KindNoConfig, drift.KindMixed, drift.KindUnknown} {
			if counts[k] > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", counts[k], kindLabel(k)))
			}
		}
		subject := plural(total, "repo behind", "repos behind")
		if !named {
			// One row per package and repository: a repository can count twice.
			subject = plural(total, "row", "rows")
		}
		lines = append([]string{fmt.Sprintf("%d %s explained: %s", total, subject, strings.Join(parts, " · "))}, lines...)
	}
	for _, f := range x.failures() {
		lines = append(lines, report.Plain("! "+f))
	}
	_, err := fmt.Fprintln(w, "\n"+strings.Join(lines, "\n"))
	return err
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func sumCounts(m map[drift.Kind]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

func kindLabel(k drift.Kind) string {
	switch k {
	case drift.KindOpenPR:
		return "open PR"
	case drift.KindNoRule:
		return "no rule"
	case drift.KindNoConfig:
		return "no config"
	case drift.KindNotAllowed:
		return "not allowed"
	}
	return string(k)
}

// driftExplainList prints one line per package and repository, for grep
// and awk, and the reads that failed on stderr.
func driftExplainList(w, stderr io.Writer, found []drift.Package, x *driftExplained) error {
	for _, f := range x.failures() {
		fmt.Fprintln(stderr, "deps-handler: "+report.Plain(f))
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ECOSYSTEM\tPACKAGE\tREPOSITORY\tVERSION\tKIND\tREASON")
	for i, p := range found {
		for _, e := range x.rows[i] {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", report.Plain(p.Ecosystem), report.Plain(p.Name), report.Plain(e.Repo),
				report.Plain(strings.Join(e.Versions, ",")), e.Kind, report.Plain(e.Reason))
		}
	}
	return tw.Flush()
}
