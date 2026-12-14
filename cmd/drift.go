package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/sglavoie/deps-handler/pkg/config"
	"github.com/sglavoie/deps-handler/pkg/drift"
	"github.com/sglavoie/deps-handler/pkg/github"
	"github.com/sglavoie/deps-handler/pkg/report"
	"github.com/spf13/cobra"
)

// newDependencyClient builds the client that reads SBOMs; tests and the
// demo build replace it.
var newDependencyClient = github.NewDependencyClient

// driftCacheAge is how long a repository's SBOM is reused before it is
// generated again.
const driftCacheAge = 6 * time.Hour

// driftParallel is how many SBOMs are generated at once. GitHub builds
// each one asynchronously, so a few at a time keeps the polling modest.
const driftParallel = 4

func newDriftCmd() *cobra.Command {
	var output *outputFormat
	var (
		repos, owners, ecosystems, packages []string
		allRepos, all, transitive, refresh  bool
		explain                             bool
		minRepos                            int
	)
	c := &cobra.Command{
		Use:   "drift",
		Short: "Show packages your repositories use at different versions",
		Long: `Compare the dependencies of the configured repositories and show the
packages they use at different versions, widest drift first: a package
some repositories use at another major version, then minor, then patch.
Versions that cannot be ordered, such as actions pinned to different
commits, come last.

Dependencies come from GitHub's dependency graph, exported as an SBOM for
each repository's default branch. The dependency graph must be enabled
(it is by default for public repositories). GitHub generates at most 100
SBOMs an hour, so each one is cached for 6 hours; --refresh generates them
again. Nothing is written to GitHub.

Only direct dependencies are compared unless --transitive is given; GitHub
tells them apart for some ecosystems only, such as npm and Go, and lists
every package as direct for the others. Only packages two or more
repositories use are shown, unless --min-repos says otherwise.

With --package, only the named packages are shown, aligned or not, with
the version each repository uses. Give a bare name, or ecosystem:name to
pick one ecosystem, such as npm:react or go:golang.org/x/net.

With --explain, each repository behind the newest version says why, as
far as GitHub shows it: an open Dependabot PR to a newer version, with its
age and checks; else a reason in its Dependabot config, such as no rule
for the package's project, version updates disabled, or an ignore or allow
list that rules the update out; else Unknown, with what is known. The
newest version any selected repository uses is the reference. With
--package, every repository using the package gets a row; without it,
only those behind. --explain reads each repository's open Dependabot PRs
and, when no PR updates the package, its Dependabot config and the
manifests needed to tell which project uses the package; nothing is
cached, and nothing is written.

With --repo, only the named repositories are compared, and with --owner
only those of the named owners; given both, --repo names repositories
of those owners. Dependabot selects them the same way.

Exits 1 if a repository's dependencies could not be read (the others are
still compared), or with --explain its PRs or config could not be read, 2 when the command line is wrong, and 130 when interrupted.`,
		Example: `  deps-handler drift
  deps-handler drift --package react --package go:golang.org/x/net
  deps-handler drift --package npm:react --explain
  deps-handler drift --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := output.resolve(cmd)
			if err != nil {
				return err
			}
			if err := checkSelection(cmd, repos, owners); err != nil {
				return err
			}
			for _, f := range []struct {
				name   string
				values []string
			}{{"ecosystem", ecosystems}, {"package", packages}} {
				if !cmd.Flags().Changed(f.name) {
					continue
				}
				if len(f.values) == 0 || gaveEmpty(cmd, f.name) {
					return usageError{fmt.Errorf("--%s needs a value", f.name)}
				}
				for i, v := range f.values {
					if f.values[i] = strings.TrimSpace(v); f.values[i] == "" || strings.HasSuffix(f.values[i], ":") {
						return usageError{fmt.Errorf("--%s has an empty value", f.name)}
					}
				}
			}
			if minRepos < 1 {
				return usageError{errors.New("--min-repos must be at least 1")}
			}
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			selected, err := filterRepos(cfg, repos, owners, allRepos)
			if err != nil {
				return usageError{err}
			}
			if len(selected) == 0 {
				return errors.New("every selected repo has skip: true; name one with --repo or add --include-skipped")
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
			defer stop()
			status := report.NewStatus(ctx, cmd.ErrOrStderr())
			defer status.Close()

			cache := openDriftCache(cmd.ErrOrStderr())
			reads := readSBOMs(ctx, cache, selected, refresh, status)
			if ctx.Err() != nil {
				return errInterrupted
			}
			if err := cache.save(); err != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), "deps-handler: warning: SBOM cache not saved:", err)
			}

			opt := drift.Options{Transitive: transitive, All: all, MinRepos: minRepos, Ecosystems: ecosystems, Packages: packages}
			if len(packages) > 0 {
				// Asking for a package by name asks where it stands everywhere.
				opt.All = true
				if !cmd.Flags().Changed("min-repos") {
					opt.MinRepos = 1
				}
			}
			inputs := driftRepos(reads)
			found := drift.Analyze(inputs, opt)
			var ex *driftExplained
			if explain {
				ex = explainDrift(ctx, found, status)
				if ctx.Err() != nil {
					return errInterrupted
				}
			}
			status.Close()
			out := cmd.OutOrStdout()
			var next string
			if len(found) > 0 && len(packages) == 0 {
				next = driftPackageCommand(found[0], repos, owners, allRepos, transitive, explain)
			}
			switch {
			case format == "json":
				err = driftJSON(out, reads, found, ex)
			case format == "list" && ex != nil:
				err = driftExplainList(out, cmd.ErrOrStderr(), found, ex)
			case format == "list":
				err = driftList(out, found)
			case ex != nil:
				err = driftExplainTable(out, reads, found, ex, len(packages) > 0, len(inputs), next)
			default:
				err = driftTable(out, reads, found, opt, len(inputs), next)
			}
			if err != nil {
				return err
			}
			for _, r := range reads {
				if r.Err != nil {
					return exitError{code: 1}
				}
			}
			if ex != nil && len(ex.failures()) > 0 {
				return exitError{code: 1}
			}
			return nil
		},
	}
	output = addOutputFlags(c, false)
	c.Flags().StringSliceVarP(&repos, "repo", "r", nil, "only compare these repos (owner/name or name; repeatable)")
	c.Flags().StringSliceVar(&owners, "owner", nil, "only compare the configured repos of these owners (repeatable)")
	c.Flags().BoolVar(&allRepos, "include-skipped", false, "also compare repos set to skip: true")
	c.Flags().StringSliceVarP(&ecosystems, "ecosystem", "e", nil, "only show packages of these ecosystems, such as npm, go, pypi or actions (repeatable)")
	c.Flags().StringSliceVarP(&packages, "package", "p", nil, "only show these packages, as name or ecosystem:name, with each repo's version (repeatable)")
	c.Flags().BoolVar(&all, "all", false, "also show packages every repo uses at the same version")
	c.Flags().BoolVar(&transitive, "transitive", false, "also compare packages only other packages depend on")
	c.Flags().IntVar(&minRepos, "min-repos", 2, "only show packages at least this many repos use")
	c.Flags().BoolVar(&refresh, "refresh", false, "generate every SBOM again rather than reuse cached ones")
	c.Flags().BoolVar(&explain, "explain", false, "say why each repo is behind: an open PR, its Dependabot config, or Unknown")
	keepEmpty(c, "repo", "owner", "ecosystem", "package")
	completeSelection(c)
	return c
}

// sbomRead is one repository's SBOM, or why it could not be read.
type sbomRead struct {
	Repo      string
	SBOM      github.SBOM
	FetchedAt time.Time
	Cached    bool
	Err       error
}

// driftRepos selects one snapshot per repository in config order. Cached
// reports under an old and a current name can have different fetch times.
func driftRepos(reads []sbomRead) []drift.Repo {
	var repos []drift.Repo
	latest := make(map[string]sbomRead)
	for _, r := range reads {
		if r.Err != nil {
			continue
		}
		name := cmp.Or(r.SBOM.Repository, r.Repo)
		key := strings.ToLower(name)
		if previous, ok := latest[key]; !ok {
			repos = append(repos, drift.Repo{Repo: name})
		} else if !r.FetchedAt.After(previous.FetchedAt) {
			continue
		}
		latest[key] = r
	}
	for i, repo := range repos {
		repos[i].Packages = latest[strings.ToLower(repo.Repo)].SBOM.Packages
	}
	return repos
}

// readSBOMs reads each repository's SBOM, from the cache when it is fresh,
// keeping the order of repos. Once GitHub refuses a report for its rate
// limit, the repositories not yet read are not asked for one.
func readSBOMs(ctx context.Context, cache *driftCache, repos []config.Repo, refresh bool, status *report.Status) []sbomRead {
	reads := make([]sbomRead, len(repos))
	var pending []int
	now := time.Now()
	for i, r := range repos {
		reads[i].Repo = r.FullName()
		if e, ok := cache.get(r.FullName()); ok && !refresh && now.Sub(e.FetchedAt) < driftCacheAge && !e.FetchedAt.After(now) {
			reads[i].SBOM, reads[i].FetchedAt, reads[i].Cached = e.SBOM, e.FetchedAt, true
			continue
		}
		pending = append(pending, i)
	}
	if len(pending) == 0 {
		return reads
	}
	status.Set("connecting to GitHub")
	client, err := newDependencyClient()
	if err != nil {
		for _, i := range pending {
			reads[i].Err = err
		}
		return reads
	}
	var (
		mu      sync.Mutex
		done    int
		limited error
		workers sync.WaitGroup
	)
	progress := func() {
		status.Set(fmt.Sprintf("reading dependency graphs · %d/%d repos", done, len(pending)))
	}
	progress()
	jobs := make(chan int)
	for range min(driftParallel, len(pending)) {
		workers.Go(func() {
			for i := range jobs {
				mu.Lock()
				stopped := limited
				mu.Unlock()
				if stopped != nil {
					reads[i].Err = stopped
				} else {
					owner, name, _ := github.ParseRepository(reads[i].Repo)
					sbom, err := github.Again(ctx, 3*time.Second, nil, func() (*github.SBOM, error) { return client.SBOM(ctx, owner, name) })
					if err != nil {
						reads[i].Err = err
						if _, ok := github.RateLimited(err); ok {
							mu.Lock()
							if limited == nil {
								limited = fmt.Errorf("not read: GitHub's SBOM rate limit was reached (%w)", err)
							}
							mu.Unlock()
						}
					} else {
						reads[i].SBOM, reads[i].FetchedAt = *sbom, time.Now()
						cache.put(reads[i].Repo, reads[i].SBOM, reads[i].FetchedAt)
					}
				}
				mu.Lock()
				done++
				progress()
				mu.Unlock()
			}
		})
	}
	for _, i := range pending {
		if ctx.Err() != nil {
			break
		}
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	return reads
}

// driftCache keeps SBOMs between runs, in the cache directory.
type driftCache struct {
	path    string
	mu      sync.Mutex
	entries map[string]driftCacheEntry
	dirty   bool
}

type driftCacheEntry struct {
	Repo      string      `json:"repo"`
	FetchedAt time.Time   `json:"fetched_at"`
	SBOM      github.SBOM `json:"sbom"`
}

type driftCacheFile struct {
	Version int               `json:"version"`
	Entries []driftCacheEntry `json:"entries"`
}

const driftCacheVersion = 1

// openDriftCache reads the cache, starting afresh when it is missing,
// unreadable or of another version: it only saves requests.
func openDriftCache(stderr io.Writer) *driftCache {
	c := &driftCache{entries: map[string]driftCacheEntry{}}
	dir, err := config.CacheDir()
	if err != nil {
		return c
	}
	c.path = filepath.Join(dir, "drift-sboms.json")
	data, err := os.ReadFile(c.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(stderr, "deps-handler: warning: SBOM cache unreadable, starting afresh:", err)
		}
		return c
	}
	var f driftCacheFile
	if json.Unmarshal(data, &f) != nil || f.Version != driftCacheVersion {
		return c
	}
	for _, e := range f.Entries {
		if e.Repo != "" {
			c.entries[strings.ToLower(e.Repo)] = e
		}
	}
	return c
}

func (c *driftCache) get(repo string) (driftCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[strings.ToLower(repo)]
	return e, ok
}

func (c *driftCache) put(repo string, sbom github.SBOM, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[strings.ToLower(repo)] = driftCacheEntry{Repo: repo, FetchedAt: at, SBOM: sbom}
	c.dirty = true
}

// save writes the cache through a temporary file, so a concurrent run
// reads either the old cache or the new one.
func (c *driftCache) save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.dirty || c.path == "" {
		return nil
	}
	f := driftCacheFile{Version: driftCacheVersion, Entries: []driftCacheEntry{}}
	for _, e := range c.entries {
		f.Entries = append(f.Entries, e)
	}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.path), ".drift-sboms-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), c.path); err != nil {
		return err
	}
	c.dirty = false
	return nil
}

var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// displayVersion shortens a commit as GitHub shows one.
func displayVersion(v string) string {
	if commitPattern.MatchString(v) {
		return v[:7]
	}
	return v
}

// versionSummary lists the versions of p with how many repositories use
// each, the first few only.
func versionSummary(p drift.Package) string {
	const shown = 4
	var parts []string
	for i, v := range p.Versions {
		if i == shown {
			parts = append(parts, fmt.Sprintf("+%d more", len(p.Versions)-shown))
			break
		}
		parts = append(parts, fmt.Sprintf("%s ×%d", displayVersion(v.Version), len(v.Repos)))
	}
	return strings.Join(parts, " · ")
}

func driftPackageCommand(p drift.Package, repos, owners []string, includeSkipped, transitive, explain bool) string {
	sub := withRepoSelection("drift --package "+shellQuote(p.Ecosystem+":"+p.Name), repos, owners, includeSkipped)
	if transitive {
		sub += " --transitive"
	}
	if explain {
		sub += " --explain"
	}
	return displayCommand(sub)
}

func driftTable(w io.Writer, reads []sbomRead, found []drift.Package, opt drift.Options, repoCount int, next string) error {
	ok := 0
	for _, r := range reads {
		if r.Err == nil {
			ok++
		}
	}
	repoTotal := fmt.Sprintf("%d %s", repoCount, plural(repoCount, "repo", "repos"))
	if len(found) == 0 {
		msg := fmt.Sprintf("no drift: the packages %s share are at the same versions", repoTotal)
		if repoCount == 1 {
			msg = "no drift across repositories: only 1 repo was read"
		}
		if len(opt.Packages) > 0 || len(opt.Ecosystems) > 0 {
			msg = "no matching packages in the repos read"
		}
		if ok == 0 {
			msg = "no dependency graphs could be read"
		}
		if _, err := fmt.Fprintln(w, msg); err != nil {
			return err
		}
	} else {
		rows := make([][]report.TableCell, 0, len(found))
		for _, p := range found {
			behind := "-"
			if p.Newest != "" && p.Level != drift.Aligned {
				behind = fmt.Sprintf("%d of %d", len(p.Behind), p.Repos)
			}
			newest := displayVersion(p.Newest)
			if newest == "" {
				newest = "-"
			}
			rows = append(rows, []report.TableCell{
				{Text: p.Name, DimSuffix: " " + p.Ecosystem},
				{Text: string(p.Level)},
				{Text: newest},
				{Text: behind},
				{Text: versionSummary(p)},
			})
		}
		if err := report.TableCells(w, []string{"PACKAGE", "DRIFT", "NEWEST", "BEHIND", "VERSIONS"}, rows); err != nil {
			return err
		}
	}
	if len(opt.Packages) > 0 {
		for _, p := range found {
			if _, err := fmt.Fprintf(w, "\n%s (%s)\n", report.Plain(p.Name), report.Plain(p.Ecosystem)); err != nil {
				return err
			}
			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
			for _, v := range p.Versions {
				fmt.Fprintf(tw, "  %s\t%s\n", report.Plain(displayVersion(v.Version)), report.Plain(strings.Join(v.Repos, ", ")))
			}
			if err := tw.Flush(); err != nil {
				return err
			}
		}
	}
	_, err := fmt.Fprintln(w, "\n"+strings.Join(driftFooter(reads, found, repoCount, next, "see each repo's version: "), "\n"))
	return err
}

// driftFooter is the summary under a drift table: how much drifts, where
// the dependency graphs came from, and the repositories not read.
func driftFooter(reads []sbomRead, found []drift.Package, repoCount int, next, nextLabel string) []string {
	ok, cached := 0, 0
	var oldest time.Time
	for _, r := range reads {
		if r.Err != nil {
			continue
		}
		ok++
		if r.Cached {
			cached++
			if oldest.IsZero() || r.FetchedAt.Before(oldest) {
				oldest = r.FetchedAt
			}
		}
	}
	repoTotal := fmt.Sprintf("%d %s", repoCount, plural(repoCount, "repo", "repos"))
	var lines []string
	if len(found) > 0 {
		drifting := 0
		for _, p := range found {
			if p.Level != drift.Aligned {
				drifting++
			}
		}
		if drifting == len(found) {
			lines = append(lines, fmt.Sprintf("%d %s across %s", drifting, plural(drifting, "package drifts", "packages drift"), repoTotal))
		} else {
			lines = append(lines, fmt.Sprintf("%d of the %d packages shown %s across %s", drifting, len(found), plural(drifting, "drifts", "drift"), repoTotal))
		}
	}
	source := fmt.Sprintf("dependency graphs: %d read from GitHub", ok-cached)
	if cached > 0 {
		age := report.RelativeTime(oldest, time.Now())
		if time.Since(oldest) < time.Minute {
			age = "just now"
		}
		source += fmt.Sprintf(", %d cached (oldest %s); --refresh regenerates them", cached, age)
	}
	lines = append(lines, source)
	for _, r := range reads {
		switch {
		case r.Err != nil:
			lines = append(lines, fmt.Sprintf("! %s: %s", r.Repo, readError(r)))
		case r.SBOM.Repository != "":
			lines = append(lines, fmt.Sprintf("note: %s is now %s on GitHub; update the config", r.Repo, r.SBOM.Repository))
		}
	}
	if next != "" {
		lines = append(lines, nextLabel+next)
	}
	for i := range lines {
		lines[i] = report.Plain(lines[i])
	}
	return lines
}

// readError is why r could not be read, without the repository name the
// error may start with.
func readError(r sbomRead) string {
	return strings.TrimPrefix(r.Err.Error(), r.Repo+": ")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// driftList prints one line per package version, for grep and awk.
func driftList(w io.Writer, found []drift.Package) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ECOSYSTEM\tPACKAGE\tDRIFT\tVERSION\tREPOS")
	for _, p := range found {
		for _, v := range p.Versions {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", report.Plain(p.Ecosystem), report.Plain(p.Name), p.Level, report.Plain(v.Version), report.Plain(strings.Join(v.Repos, ",")))
		}
	}
	return tw.Flush()
}

func driftJSON(w io.Writer, reads []sbomRead, found []drift.Package, ex *driftExplained) error {
	type repo struct {
		Repo      string     `json:"repo"`
		Cached    bool       `json:"cached"`
		FetchedAt *time.Time `json:"fetched_at"`
		Packages  int        `json:"packages"`
		RenamedTo string     `json:"renamed_to,omitempty"`
		Error     string     `json:"error,omitempty"`
		// Set with --explain, for the reads that failed.
		PRsError    string `json:"pull_requests_error,omitempty"`
		ConfigError string `json:"config_error,omitempty"`
	}
	type pkg struct {
		drift.Package
		Explanations []drift.Explanation `json:"explanations,omitempty"`
	}
	doc := struct {
		Repos    []repo `json:"repos"`
		Packages []pkg  `json:"packages"`
	}{Repos: []repo{}, Packages: []pkg{}}
	for _, r := range reads {
		e := repo{Repo: r.Repo, Cached: r.Cached}
		if r.Err != nil {
			e.Error = readError(r)
		} else {
			at := r.FetchedAt
			e.FetchedAt, e.Packages, e.RenamedTo = &at, len(r.SBOM.Packages), r.SBOM.Repository
		}
		if ev := ex.evidence(cmp.Or(r.SBOM.Repository, r.Repo)); ev != nil {
			if ev.PRsErr != nil {
				e.PRsError = ev.PRsErr.Error()
			}
			if ev.ConfigErr != nil {
				e.ConfigError = ev.ConfigErr.Error()
			}
		}
		doc.Repos = append(doc.Repos, e)
	}
	for i, p := range found {
		for j := range p.Versions {
			if p.Versions[j].Repos == nil {
				p.Versions[j].Repos = []string{}
			}
		}
		e := pkg{Package: p}
		if ex != nil {
			e.Explanations = ex.rows[i]
		}
		doc.Packages = append(doc.Packages, e)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}
