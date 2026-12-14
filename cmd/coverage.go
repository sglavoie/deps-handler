package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/sglavoie/deps-handler/pkg/config"
	"github.com/sglavoie/deps-handler/pkg/coverage"
	"github.com/sglavoie/deps-handler/pkg/github"
	"github.com/sglavoie/deps-handler/pkg/report"
	"github.com/spf13/cobra"
)

// newCoverageClient builds the client that reads repository files; tests
// and the demo build replace it.
var newCoverageClient = github.NewCoverageClient

// coverageParallel is how many repositories are audited at once.
const coverageParallel = 4

func newCoverageCmd() *cobra.Command {
	var output *outputFormat
	var (
		repos, owners []string
		allRepos      bool
	)
	c := &cobra.Command{
		Use:   "coverage",
		Short: "Show the projects Dependabot's version updates miss",
		Long: `Audit the default branch of each configured repository: find its npm,
Go module, Docker and GitHub Actions projects, and check each one against
the version-update rules of .github/dependabot.yml (or .yaml). A project
is an ecosystem in a directory, counted once.

  Covered    a rule applies to it
  Missing    no rule does: a confirmed gap
  Disabled   its rule sets open-pull-requests-limit: 0
  Uncertain  the evidence cannot settle it, as when its rule checks
             another branch or a workspace definition cannot be read

An npm workspace member is covered by its root's rule, so it has no row of
its own; a project with a package.json the root's workspaces do not claim
is independent and needs its own rule. Patterns under directories are
matched as Dependabot does; directory takes none.

For the missing projects, copyable YAML says what to add, and where: the
entries for the updates list of an existing config, or a whole starter
config for a repository without one. Nothing is written to GitHub.

Coverage means a rule applies, not that a PR will be opened or that the
dependencies are current.

With --repo, only the named repositories are audited, and with --owner
only those of the named owners; given both, --repo names repositories
of those owners. Dependabot selects them the same way.

Exits 0 when every repository was audited, gaps or not; 1 if a repository
could not be read or its config cannot be parsed (the others are still
audited), 2 when the command line is wrong, and 130 when interrupted.`,
		Example: `  deps-handler coverage
  deps-handler coverage --owner acme
  deps-handler coverage --json | jq '.repos[].projects[] | select(.coverage == "missing")'`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := output.resolve(cmd)
			if err != nil {
				return err
			}
			if err := checkSelection(cmd, repos, owners); err != nil {
				return err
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
			audits := auditRepos(ctx, selected, status)
			if ctx.Err() != nil {
				return errInterrupted
			}
			status.Close()

			out := cmd.OutOrStdout()
			switch format {
			case "json":
				err = coverageJSON(out, audits)
			case "list":
				err = coverageList(out, cmd.ErrOrStderr(), audits)
			default:
				err = coverageTable(out, audits)
			}
			if err != nil {
				return err
			}
			for _, a := range audits {
				if a.Err != nil {
					return exitError{code: 1}
				}
			}
			return nil
		},
	}
	output = addOutputFlags(c, false)
	c.Flags().StringSliceVarP(&repos, "repo", "r", nil, "only audit these repos (owner/name or name; repeatable)")
	c.Flags().StringSliceVar(&owners, "owner", nil, "only audit the configured repos of these owners (repeatable)")
	c.Flags().BoolVar(&allRepos, "include-skipped", false, "also audit repos set to skip: true")
	keepEmpty(c, "repo", "owner")
	completeSelection(c)
	return c
}

// repoAudit is one repository's coverage, or why it could not be audited.
type repoAudit struct {
	Repo   string
	Branch string
	// Config is the Dependabot config read, empty when there is none.
	Config string
	Result coverage.Result
	Err    error
}

// auditRepos audits each repository, keeping the order of repos.
func auditRepos(ctx context.Context, repos []config.Repo, status *report.Status) []repoAudit {
	audits := make([]repoAudit, len(repos))
	for i, r := range repos {
		audits[i].Repo = r.FullName()
	}
	status.Set("connecting to GitHub")
	client, err := newCoverageClient()
	if err != nil {
		for i := range audits {
			audits[i].Err = err
		}
		return audits
	}
	var (
		mu      sync.Mutex
		done    int
		workers sync.WaitGroup
	)
	progress := func() { status.Set(fmt.Sprintf("auditing Dependabot coverage · %d/%d repos", done, len(audits))) }
	progress()
	jobs := make(chan int)
	for range min(coverageParallel, len(audits)) {
		workers.Go(func() {
			for i := range jobs {
				auditRepo(ctx, client, &audits[i])
				mu.Lock()
				done++
				progress()
				mu.Unlock()
			}
		})
	}
	for i := range audits {
		if ctx.Err() != nil {
			break
		}
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	return audits
}

func auditRepo(ctx context.Context, client github.CoverageClient, a *repoAudit) {
	owner, name, err := github.ParseRepository(a.Repo)
	if err != nil {
		a.Err = err
		return
	}
	tree, err := github.Again(ctx, 3*time.Second, nil, func() (*github.Tree, error) { return client.DefaultTree(ctx, owner, name) })
	if err != nil {
		a.Err = err
		return
	}
	a.Branch = tree.Branch
	snap := coverage.Snapshot{Branch: tree.Branch, Paths: tree.Paths, Truncated: tree.Truncated, Files: map[string][]byte{}}
	var notes []string
	for _, p := range []string{".github/dependabot.yml", ".github/dependabot.yaml"} {
		if !slices.Contains(tree.Paths, p) {
			continue
		}
		if snap.ConfigPath != "" {
			notes = append(notes, "both .github/dependabot.yml and .yaml exist; only .yml was read")
			break
		}
		text, err := github.Again(ctx, 3*time.Second, nil, func() ([]byte, error) { return client.FileText(ctx, owner, name, p) })
		if err == nil && text == nil {
			err = errors.New("listed but not found")
		}
		if err != nil {
			a.Err = fmt.Errorf("read %s: %w", p, err)
			return
		}
		snap.ConfigPath, snap.Config = p, text
	}
	a.Config = snap.ConfigPath
	// A workspace definition that cannot be read leaves its members
	// uncertain rather than failing the audit.
	for _, p := range coverage.WorkspaceFiles(tree.Paths) {
		if text, err := client.FileText(ctx, owner, name, p); err == nil && text != nil {
			snap.Files[p] = text
		}
	}
	a.Result, a.Err = coverage.Audit(snap)
	a.Result.Notes = append(a.Result.Notes, notes...)
}

// auditError is why a could not be audited, without the repository name
// the error may start with.
func auditError(a repoAudit) string {
	return strings.TrimPrefix(a.Err.Error(), a.Repo+": ")
}

func coverageLabel(s coverage.Status) string {
	return strings.ToUpper(string(s[:1])) + string(s[1:])
}

func coverageTable(w io.Writer, audits []repoAudit) error {
	var rows [][]report.TableCell
	counts := map[coverage.Status]int{}
	audited := 0
	for _, a := range audits {
		if a.Err != nil {
			continue
		}
		audited++
		for _, p := range a.Result.Projects {
			counts[p.Coverage]++
			note := p.Reason
			if p.Coverage == coverage.Missing {
				note = ""
			}
			if len(p.Members) > 0 {
				note = strings.TrimPrefix(note+"; ", "; ") + fmt.Sprintf("with %d workspace %s", len(p.Members), plural(len(p.Members), "member", "members"))
			}
			rows = append(rows, []report.TableCell{{Text: a.Repo}, {Text: p.Ecosystem}, {Text: p.Directory}, {Text: coverageLabel(p.Coverage)}, {Text: note}})
		}
	}
	total := 0
	for _, n := range counts {
		total += n
	}
	if total == 0 {
		msg := "no npm, Go, Docker or GitHub Actions projects found"
		if audited == 0 {
			msg = "no repository could be audited"
		}
		if _, err := fmt.Fprintln(w, msg); err != nil {
			return err
		}
	} else if err := report.TableCells(w, []string{"REPOSITORY", "ECOSYSTEM", "DIRECTORY", "COVERAGE", "NOTE"}, rows); err != nil {
		return err
	}

	for _, a := range audits {
		s := a.Result.Suggestion
		if a.Err != nil || s == nil {
			continue
		}
		where := fmt.Sprintf("%s: add under updates: in %s", a.Repo, s.Path)
		if !s.Append {
			where = fmt.Sprintf("%s: no Dependabot config; create %s", a.Repo, s.Path)
		}
		// Plain flattens newlines, so each YAML line is cleaned alone.
		lines := strings.Split(strings.TrimSuffix(s.YAML, "\n"), "\n")
		for i := range lines {
			lines[i] = report.Plain(lines[i])
		}
		if _, err := fmt.Fprintf(w, "\n%s\n\n%s\n", report.Plain(where), strings.Join(lines, "\n")); err != nil {
			return err
		}
	}

	repoTotal := fmt.Sprintf("%d %s", audited, plural(audited, "repo", "repos"))
	var lines []string
	if total > 0 {
		summary := fmt.Sprintf("%d of %d projects covered across %s", counts[coverage.Covered], total, repoTotal)
		for _, s := range []coverage.Status{coverage.Missing, coverage.Uncertain, coverage.Disabled} {
			if counts[s] > 0 {
				summary += fmt.Sprintf(" · %d %s", counts[s], s)
			}
		}
		lines = append(lines, summary)
	}
	for _, a := range audits {
		if a.Err != nil {
			lines = append(lines, fmt.Sprintf("! %s: %s", a.Repo, auditError(a)))
			continue
		}
		for _, n := range a.Result.Notes {
			lines = append(lines, fmt.Sprintf("note: %s: %s", a.Repo, n))
		}
	}
	if counts[coverage.Missing] > 0 || counts[coverage.Uncertain] > 0 {
		lines = append(lines, "coverage means a version-update rule applies, not that a PR will be opened")
	}
	for i := range lines {
		lines[i] = report.Plain(lines[i])
	}
	_, err := fmt.Fprintln(w, "\n"+strings.Join(lines, "\n"))
	return err
}

// coverageList prints one line per project, for grep and awk, and the
// repositories that could not be audited on stderr.
func coverageList(w, stderr io.Writer, audits []repoAudit) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "REPOSITORY\tECOSYSTEM\tDIRECTORY\tCOVERAGE")
	for _, a := range audits {
		if a.Err != nil {
			fmt.Fprintf(stderr, "deps-handler: %s: %s\n", report.Plain(a.Repo), report.Plain(auditError(a)))
			continue
		}
		for _, p := range a.Result.Projects {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", report.Plain(a.Repo), p.Ecosystem, report.Plain(p.Directory), coverageLabel(p.Coverage))
		}
	}
	return tw.Flush()
}

func coverageJSON(w io.Writer, audits []repoAudit) error {
	type repo struct {
		Repo       string               `json:"repo"`
		Branch     string               `json:"default_branch,omitempty"`
		Config     *string              `json:"config"`
		Error      string               `json:"error,omitempty"`
		Projects   []coverage.Project   `json:"projects"`
		Notes      []string             `json:"notes,omitempty"`
		Suggestion *coverage.Suggestion `json:"suggestion,omitempty"`
	}
	doc := struct {
		Repos   []repo         `json:"repos"`
		Summary map[string]int `json:"summary"`
	}{Repos: []repo{}, Summary: map[string]int{"covered": 0, "missing": 0, "uncertain": 0, "disabled": 0, "errors": 0}}
	for _, a := range audits {
		e := repo{Repo: a.Repo, Projects: []coverage.Project{}}
		if a.Err != nil {
			e.Error = auditError(a)
			doc.Summary["errors"]++
		} else {
			e.Branch, e.Projects, e.Notes, e.Suggestion = a.Branch, a.Result.Projects, a.Result.Notes, a.Result.Suggestion
			if a.Config != "" {
				e.Config = &a.Config
			}
			for _, p := range e.Projects {
				doc.Summary[string(p.Coverage)]++
			}
		}
		doc.Repos = append(doc.Repos, e)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}
