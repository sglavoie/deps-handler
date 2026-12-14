package drift

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/sglavoie/deps-handler/pkg/coverage"
	"github.com/sglavoie/deps-handler/pkg/dependabot"
	"github.com/sglavoie/deps-handler/pkg/github"
	"github.com/sglavoie/deps-handler/pkg/policy"
)

// Evidence is what is known of one repository beyond its SBOM, read once
// and shared by every package explained for it.
type Evidence struct {
	// PRs are the open Dependabot PRs, PRsUnread how many more GitHub
	// counted but did not return, and PRsErr why none could be read.
	PRs       []github.PullRequest
	PRsUnread int
	PRsErr    error
	// Coverage is the audit of the default branch; ConfigErr says why
	// there is none.
	Coverage  *coverage.Result
	ConfigErr error
	// ConfigPath is the Dependabot config, empty when there is none.
	ConfigPath string
	// Read returns a file of the default branch, nil when it is missing.
	Read func(path string) ([]byte, error)
	// Now is when the evidence was read, which ages are measured against.
	Now time.Time
}

// Kind sorts explanations, for scripts.
type Kind string

const (
	KindNewest     Kind = "newest"
	KindOpenPR     Kind = "open-pr"
	KindIgnored    Kind = "ignored"
	KindNotAllowed Kind = "not-allowed"
	KindDisabled   Kind = "disabled"
	KindNoRule     Kind = "no-rule"
	KindNoConfig   Kind = "no-config"
	// KindMixed is a package in several projects with different reasons.
	KindMixed   Kind = "mixed"
	KindUnknown Kind = "unknown"
)

// Explanation is why one repository uses the versions it does of a package.
type Explanation struct {
	Repo     string   `json:"repo"`
	Versions []string `json:"versions"`
	Kind     Kind     `json:"kind"`
	Reason   string   `json:"reason"`
	PR       *PRState `json:"pull_request,omitempty"`
	// Directories are the projects the reason is about, when known.
	Directories []string `json:"directories,omitempty"`
}

// PRState is the open Dependabot PR that updates a package.
type PRState struct {
	Number   int       `json:"number"`
	URL      string    `json:"url"`
	Target   string    `json:"target"`
	OpenedAt time.Time `json:"opened_at"`
	Draft    bool      `json:"draft"`
	// Checks is passing, failing, pending or none.
	Checks  string   `json:"checks"`
	Failing []string `json:"failing,omitempty"`
	// FailingSince is when the earliest failure on the head commit was
	// reported: how long the PR has stood failing as it is now.
	FailingSince *time.Time `json:"failing_since,omitempty"`
	Conflicting  bool       `json:"conflicting"`
	// Others counts the other open PRs that update the package.
	Others int `json:"other_prs"`
}

// UpToDate reports whether repo uses only the newest version of p, or the
// one version every repository shares.
func (p Package) UpToDate(repo string) bool {
	vs := p.RepoVersions(repo)
	if p.Level == Aligned {
		return len(vs) > 0
	}
	return p.Newest != "" && len(vs) == 1 && vs[0] == p.Newest
}

// RepoVersions are the versions of p repo uses, in the order of p.Versions.
func (p Package) RepoVersions(repo string) []string {
	var out []string
	for _, v := range p.Versions {
		if slices.Contains(v.Repos, repo) {
			out = append(out, v.Version)
		}
	}
	return out
}

// RepoOrder lists the repositories using p, those on the newest version
// first, each once.
func (p Package) RepoOrder() []string {
	var out []string
	for _, v := range p.Versions {
		for _, r := range v.Repos {
			if !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}
	return out
}

// Explain says why repo is not on the newest version of p: an open PR,
// else a reason in its Dependabot config, else Unknown. ev may be nil for
// a repository that is up to date.
func Explain(p Package, repo string, ev *Evidence) Explanation {
	e := Explanation{Repo: repo, Versions: p.RepoVersions(repo)}
	if p.UpToDate(repo) {
		e.Kind, e.Reason = KindNewest, "Newest among selected repos"
		if p.Level == Aligned && len(p.Versions) == 1 && len(p.Versions[0].Repos) > 1 {
			e.Reason = "Same version as every other selected repo"
		}
		return e
	}
	if ev == nil {
		e.Kind, e.Reason = KindUnknown, "Unknown — not read"
		return e
	}
	// The jump Dependabot would propose starts at the oldest version in use.
	from := ""
	for _, v := range e.Versions {
		if _, ok := parseVersion(p.Ecosystem, v); ok {
			from = v
		}
	}
	to := p.Newest

	if pr := matchPR(p, ev.PRs, ev.Now); pr != nil {
		e.Kind, e.PR = KindOpenPR, pr
		e.Reason = prReason(*pr, ev.Now)
		return e
	}
	e.Kind, e.Reason, e.Directories = ruleReason(p, ev, from, to)
	if e.Kind != KindUnknown {
		return e
	}
	var why []string
	if e.Reason != "" {
		why = append(why, e.Reason)
	}
	switch {
	case to == "":
		why = append(why, "versions cannot be ordered, so none is newest")
	case from == "":
		why = append(why, fmt.Sprintf("%s cannot be ordered against %s", strings.Join(e.Versions, ", "), to))
	}
	switch {
	case ev.PRsErr != nil:
		why = append(why, "open PRs could not be read")
	case ev.PRsUnread > 0:
		why = append(why, fmt.Sprintf("no matching PR among the %d open PRs read (%d more unread)", len(ev.PRs), ev.PRsUnread))
	default:
		why = append(why, "no matching open PR")
	}
	e.Reason = "Unknown — " + strings.Join(why, ", ")
	return e
}

// NeedsConfig reports whether explaining p takes the repository's
// Dependabot config: whether no open PR in ev updates it.
func NeedsConfig(p Package, ev *Evidence) bool {
	return ev.PRsErr != nil || matchPR(p, ev.PRs, ev.Now) == nil
}

// matchPR finds the open PR updating p, by ecosystem and by the dependency
// metadata of its commits, which lists every member of a grouped update.
// With several, the one to the highest version is kept.
func matchPR(p Package, prs []github.PullRequest, now time.Time) *PRState {
	var best *PRState
	var bestPR github.PullRequest
	found := 0
	for _, pr := range prs {
		if eco := dependabot.BranchEcosystem(pr.HeadRef); eco != "" && Ecosystem(eco) != p.Ecosystem {
			continue
		}
		target, ok := "", false
		for _, c := range pr.Commits {
			for _, d := range dependabot.ParseCommitMessage(c.Message) {
				if key(p.Ecosystem, d.Name) == key(p.Ecosystem, p.Name) {
					target, ok = d.Version, true
				}
			}
		}
		if !ok {
			continue
		}
		found++
		if best != nil && !newer(p.Ecosystem, target, best.Target) {
			continue
		}
		best, bestPR = &PRState{Number: pr.Number, URL: pr.URL, Target: target, OpenedAt: pr.CreatedAt, Draft: pr.IsDraft}, pr
	}
	if best == nil {
		return nil
	}
	best.Others = found - 1
	best.Conflicting = bestPR.Mergeable == "CONFLICTING"
	best.Checks = "none"
	pending, passed := false, false
	for _, c := range policy.LatestChecks(bestPR.Checks) {
		switch c.State {
		case github.CheckFailed:
			if !slices.Contains(best.Failing, c.Name) {
				best.Failing = append(best.Failing, c.Name)
			}
			if !c.At.IsZero() && (best.FailingSince == nil || c.At.Before(*best.FailingSince)) {
				at := c.At
				best.FailingSince = &at
			}
		case github.CheckPending:
			pending = true
		case github.CheckPassed:
			passed = true
		}
	}
	switch {
	case len(best.Failing) > 0:
		best.Checks = "failing"
	case pending:
		best.Checks = "pending"
	case passed:
		best.Checks = "passing"
	}
	return best
}

// newer reports whether a is a higher version than b; one that cannot be
// ordered is never higher.
func newer(eco, a, b string) bool {
	va, oka := parseVersion(eco, a)
	vb, okb := parseVersion(eco, b)
	return oka && (!okb || va.compare(vb) > 0)
}

func prReason(pr PRState, now time.Time) string {
	s := fmt.Sprintf("PR #%d to %s open %s", pr.Number, displayVersion(pr.Target), age(now.Sub(pr.OpenedAt)))
	if pr.Draft {
		s = "Draft " + s
	}
	switch pr.Checks {
	case "failing":
		names := pr.Failing
		if len(names) > 2 {
			names = append(names[:2:2], fmt.Sprintf("%d more", len(pr.Failing)-2))
		}
		s += ", " + strings.Join(names, ", ") + " failing"
		if pr.FailingSince != nil {
			s += " for " + age(now.Sub(*pr.FailingSince))
		}
	case "pending":
		s += ", checks pending"
	case "passing":
		s += ", checks passing"
	default:
		s += ", no checks"
	}
	if pr.Conflicting {
		s += ", has conflicts"
	}
	if pr.Others > 0 {
		s += fmt.Sprintf(" (+%d more %s)", pr.Others, plural(pr.Others, "PR", "PRs"))
	}
	return s
}

func age(d time.Duration) string {
	switch {
	case d >= 24*time.Hour:
		n := int(d / (24 * time.Hour))
		return fmt.Sprintf("%d %s", n, plural(n, "day", "days"))
	case d >= time.Hour:
		n := int(d / time.Hour)
		return fmt.Sprintf("%d %s", n, plural(n, "hour", "hours"))
	}
	return "under an hour"
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func displayVersion(v string) string {
	if commit.MatchString(v) {
		return v[:7]
	}
	return v
}

// configEcosystems are the package-ecosystem values of a Dependabot config
// that update each package URL type, and whether coverage locates their
// projects.
var configEcosystems = map[string]struct {
	names   []string
	audited bool
}{
	"npm":           {[]string{"npm", "bun"}, true},
	"golang":        {[]string{"gomod"}, true},
	"githubactions": {[]string{"github-actions"}, true},
	"docker":        {[]string{"docker"}, true},
	"pypi":          {[]string{"pip", "uv", "pipenv", "poetry"}, false},
	"gem":           {[]string{"bundler"}, false},
	"cargo":         {[]string{"cargo"}, false},
	"composer":      {[]string{"composer"}, false},
	"nuget":         {[]string{"nuget"}, false},
	"maven":         {[]string{"maven", "gradle"}, false},
	"pub":           {[]string{"pub"}, false},
	"hex":           {[]string{"mix"}, false},
	"swift":         {[]string{"swift"}, false},
}

type outcome struct {
	kind   Kind
	reason string
}

// ruleReason looks in the Dependabot config for why no PR updates p from
// one version to the other. An Unknown kind comes with what is known, or
// no reason at all.
func ruleReason(p Package, ev *Evidence, from, to string) (Kind, string, []string) {
	switch {
	case ev.ConfigErr != nil:
		return KindUnknown, "Dependabot config could not be read", nil
	case ev.ConfigPath == "":
		return KindNoConfig, "No Dependabot config", nil
	}
	ecos, known := configEcosystems[p.Ecosystem]
	if !known {
		return KindUnknown, fmt.Sprintf("Dependabot support for %s is not known", p.Ecosystem), nil
	}
	if !ecos.audited {
		// Without the projects, only a config with no rule at all settles it.
		var outs []outcome
		for _, r := range ev.Coverage.Rules {
			if slices.Contains(ecos.names, r.Ecosystem) {
				outs = append(outs, ruleBlock(r, ev.ConfigPath, p, from, to))
			}
		}
		if len(outs) == 0 {
			return KindNoRule, fmt.Sprintf("No Dependabot rule for %s in %s", strings.Join(ecos.names, " or "), ev.ConfigPath), nil
		}
		if k, reason := combine(outs); k != KindUnknown && k != KindMixed {
			return k, reason, nil
		}
		return KindUnknown, fmt.Sprintf("%s projects are not located, so which rule applies is not known", p.Ecosystem), nil
	}

	var cands []coverage.Project
	for _, proj := range ev.Coverage.Projects {
		if slices.Contains(ecos.names, proj.Ecosystem) {
			cands = append(cands, proj)
		}
	}
	if len(cands) == 0 {
		return KindUnknown, fmt.Sprintf("no %s project found on the default branch", ecos.names[0]), nil
	}
	owners, unread := cands, []string(nil)
	if len(cands) > 1 {
		owners, unread = owning(p, ev, cands)
	}
	if len(owners) > 0 {
		var outs []outcome
		var dirs []string
		for _, o := range owners {
			outs = append(outs, projectOutcome(o, ev.ConfigPath, p, from, to))
			dirs = append(dirs, o.Directory)
		}
		k, reason := combine(outs)
		return k, reason, dirs
	}
	// No manifest names the package: it is settled only if every project
	// would say the same.
	var outs []outcome
	var where []string
	for _, c := range cands {
		o := projectOutcome(c, ev.ConfigPath, p, from, to)
		outs = append(outs, o)
		label := string(c.Coverage)
		if o.kind == KindIgnored || o.kind == KindNotAllowed {
			label = string(o.kind)
		}
		where = append(where, fmt.Sprintf("%s (%s)", c.Directory, label))
	}
	if k, reason := combine(outs); k != KindMixed && k != KindUnknown {
		return k, reason, nil
	}
	why := fmt.Sprintf("%s could be in %s", p.Name, strings.Join(where, " or "))
	if len(unread) > 0 {
		why += "; could not read " + strings.Join(unread, ", ")
	} else {
		why += "; no manifest names it"
	}
	return KindUnknown, why, nil
}

// combine merges the outcomes of several projects: the same kind keeps
// every distinct reason, different kinds are Mixed.
func combine(outs []outcome) (Kind, string) {
	k := outs[0].kind
	var reasons []string
	for _, o := range outs {
		if o.kind != k {
			k = KindMixed
		}
		if !slices.Contains(reasons, o.reason) && o.reason != "" {
			reasons = append(reasons, o.reason)
		}
	}
	return k, strings.Join(reasons, "; ")
}

// owning are the projects of cands whose manifests, or a workspace
// member's, name p; unread lists the manifests that could not be read.
// shortcut: reads package.json and go.mod only; actions and Docker
// projects stay ambiguous until their files are read too.
func owning(p Package, ev *Evidence, cands []coverage.Project) (owners []coverage.Project, unread []string) {
	for _, c := range cands {
		file := map[string]string{"npm": "package.json", "bun": "package.json", "gomod": "go.mod"}[c.Ecosystem]
		if file == "" || ev.Read == nil {
			continue
		}
		for _, dir := range append([]string{c.Directory}, c.Members...) {
			path := strings.TrimPrefix(strings.TrimSuffix(dir, "/")+"/"+file, "/")
			text, err := ev.Read(path)
			if err != nil || text == nil {
				unread = append(unread, path)
				continue
			}
			if names(file, text, p) {
				owners = append(owners, c)
				break
			}
		}
	}
	return owners, unread
}

// names reports whether a manifest declares p.
func names(file string, text []byte, p Package) bool {
	if file == "go.mod" {
		for _, line := range strings.Split(string(text), "\n") {
			f := strings.Fields(line)
			if len(f) > 0 && f[0] == "require" {
				f = f[1:]
			}
			if len(f) > 0 && f[0] == p.Name {
				return true
			}
		}
		return false
	}
	var manifest map[string]json.RawMessage
	if json.Unmarshal(text, &manifest) != nil {
		return false
	}
	for _, field := range []string{"dependencies", "devDependencies", "peerDependencies", "optionalDependencies"} {
		var deps map[string]json.RawMessage
		if json.Unmarshal(manifest[field], &deps) == nil {
			if _, ok := deps[p.Name]; ok {
				return true
			}
		}
	}
	return false
}

func projectOutcome(proj coverage.Project, configPath string, p Package, from, to string) outcome {
	switch proj.Coverage {
	case coverage.Missing:
		return outcome{KindNoRule, fmt.Sprintf("No matching Dependabot rule for %s", proj.Directory)}
	case coverage.Disabled:
		return outcome{KindDisabled, fmt.Sprintf("Version updates disabled for %s (updates[%d])", proj.Directory, proj.Rule.Index)}
	case coverage.Uncertain:
		return outcome{KindUnknown, fmt.Sprintf("%s: %s", proj.Directory, proj.Reason)}
	}
	o := ruleBlock(*proj.Rule, configPath, p, from, to)
	if o.kind == KindUnknown && o.reason == "" {
		o.reason = fmt.Sprintf("covered by updates[%d] for %s", proj.Rule.Index, proj.Directory)
	}
	return o
}

// ruleBlock checks whether r's ignore or allow lists keep it from
// proposing p's update. Unknown with no reason means nothing does.
func ruleBlock(r coverage.Rule, configPath string, p Package, from, to string) outcome {
	maybe := ""
	for _, ig := range r.Ignore {
		if !nameMatches(ig.DependencyName, p.Name) {
			continue
		}
		subject := ig.DependencyName
		if len(ig.Versions) == 0 && len(ig.UpdateTypes) == 0 {
			return outcome{KindIgnored, fmt.Sprintf("All updates ignored for %s in %s", subject, configPath)}
		}
		if len(ig.UpdateTypes) > 0 {
			if level := jump(p.Ecosystem, from, to); level == "" {
				maybe = "update-types " + strings.Join(ig.UpdateTypes, ", ")
			} else if slices.Contains(ig.UpdateTypes, "version-update:semver-"+string(level)) {
				name := strings.ToUpper(string(level[:1])) + string(level[1:])
				return outcome{KindIgnored, fmt.Sprintf("%s updates ignored for %s in %s", name, subject, configPath)}
			}
		}
		for _, v := range ig.Versions {
			in, ok := inRange(p.Ecosystem, v, to)
			if in {
				return outcome{KindIgnored, fmt.Sprintf("Versions %s ignored for %s in %s", v, subject, configPath)}
			}
			if !ok {
				maybe = "versions " + v
			}
		}
	}
	if maybe != "" {
		return outcome{KindUnknown, fmt.Sprintf("an ignore rule for %s (%s) in %s may apply", p.Name, maybe, configPath)}
	}
	if len(r.Allow) > 0 {
		for _, a := range r.Allow {
			// An allow by dependency type alone may let anything through.
			if a.DependencyName == "" || nameMatches(a.DependencyName, p.Name) {
				return outcome{KindUnknown, ""}
			}
		}
		return outcome{KindNotAllowed, fmt.Sprintf("%s is not in the allow list of updates[%d] in %s", p.Name, r.Index, configPath)}
	}
	return outcome{KindUnknown, ""}
}

// nameMatches reports whether a dependency-name, where * matches any
// characters, names name.
func nameMatches(pattern, name string) bool {
	if pattern == "" {
		return false
	}
	re := "(?i)^" + strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*") + "$"
	ok, _ := regexp.MatchString(re, name)
	return ok
}

// jump is the size of the update from one version to the other, or ""
// when it cannot be told or is no update.
func jump(eco, from, to string) Level {
	a, oka := parseVersion(eco, from)
	b, okb := parseVersion(eco, to)
	if !oka || !okb || b.compare(a) <= 0 {
		return ""
	}
	switch {
	case a.part(0) != b.part(0):
		return Major
	case a.part(1) != b.part(1):
		return Minor
	}
	return Patch
}

var opSpace = regexp.MustCompile(`(>=|<=|!=|==|>|<|=)\s+`)

// inRange reports whether v is in a Dependabot ignore range: alternatives
// split by ||, each comparators split by commas or spaces, all of which
// must hold. A comparator is an operator and a version, or a version with
// wildcards (4.x, 4.*, 4) matching its prefix. ok is false for syntax it
// does not read, such as ^, ~ or Maven's brackets.
func inRange(eco, expr, v string) (in, ok bool) {
	target, valid := parseVersion(eco, v)
	if !valid {
		return false, false
	}
	for _, alt := range strings.Split(expr, "||") {
		alt = opSpace.ReplaceAllString(alt, "$1")
		parts := strings.FieldsFunc(alt, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
		if len(parts) == 0 {
			return false, false
		}
		all := true
		for _, c := range parts {
			holds, ok := comparator(eco, c, target)
			if !ok {
				return false, false
			}
			all = all && holds
		}
		if all {
			return true, true
		}
	}
	return false, true
}

func comparator(eco, c string, target version) (bool, bool) {
	op := ""
	for _, o := range []string{">=", "<=", "!=", "==", ">", "<", "="} {
		if strings.HasPrefix(c, o) {
			op, c = o, c[len(o):]
			break
		}
	}
	if c == "" || strings.ContainsAny(c, "^~[]()") {
		return false, false
	}
	if op == "" {
		if c == "*" || strings.EqualFold(c, "x") {
			return true, true
		}
		// A bare version matches its prefix: 4, 4.x and 4.* all hold 4.2.1.
		trimmed := strings.TrimRight(strings.TrimRight(c, "*xX"), ".")
		pv, ok := parseVersion(eco, trimmed)
		if !ok {
			return false, false
		}
		if pv.pre != "" || len(pv.nums) >= 3 && trimmed == c {
			return target.compare(pv) == 0, true
		}
		for i, n := range pv.nums {
			if target.part(i) != n {
				return false, true
			}
		}
		return true, true
	}
	pv, ok := parseVersion(eco, c)
	if !ok {
		return false, false
	}
	n := target.compare(pv)
	switch op {
	case ">=":
		return n >= 0, true
	case "<=":
		return n <= 0, true
	case ">":
		return n > 0, true
	case "<":
		return n < 0, true
	case "!=":
		return n != 0, true
	}
	return n == 0, true
}
