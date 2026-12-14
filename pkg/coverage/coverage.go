// Package coverage compares the projects a repository holds with the
// version-update rules of its Dependabot config: which ecosystem and
// directory pairs a rule applies to, and which no rule reaches.
package coverage

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Snapshot is what an audit reads of one repository's default branch.
type Snapshot struct {
	// Branch is the default branch's name.
	Branch string
	// Paths are the branch's files, relative to the repository root.
	Paths []string
	// Truncated is set when GitHub listed only part of the files.
	Truncated bool
	// ConfigPath is .github/dependabot.yml or .yaml, empty when the
	// repository has neither; Config is its text.
	ConfigPath string
	Config     []byte
	// Files holds the workspace definitions WorkspaceFiles asked for. One
	// missing from it could not be read.
	Files map[string][]byte
}

// Status is whether a version-update rule applies to a project.
type Status string

const (
	Covered Status = "covered"
	// Missing is a confirmed gap: no rule applies.
	Missing Status = "missing"
	// Disabled is a rule with open-pull-requests-limit: 0, which turns
	// version updates off on purpose.
	Disabled Status = "disabled"
	// Uncertain is a project the evidence cannot settle.
	Uncertain Status = "uncertain"
)

// Project is one ecosystem in one directory, counted once.
type Project struct {
	Ecosystem string `json:"ecosystem"`
	// Directory is as Dependabot's directory key takes it: / is the root.
	Directory string `json:"directory"`
	Coverage  Status `json:"coverage"`
	// Reason says why a project is not plainly covered.
	Reason string `json:"reason,omitempty"`
	// Members are the npm workspace members whose updates this project's
	// rule carries, so they have no row of their own.
	Members []string `json:"workspace_members,omitempty"`
	// Rule is the rule that covers or disables the project.
	Rule *Rule `json:"-"`
}

// Result is one repository's audit.
type Result struct {
	Projects []Project `json:"projects"`
	// Rules are the config's version-update rules.
	Rules []Rule `json:"-"`
	// Notes are caveats that apply to the whole repository.
	Notes []string `json:"notes,omitempty"`
	// Suggestion is YAML for the missing projects: entries to add under
	// updates in ConfigPath, or a whole starter config when there is none.
	Suggestion *Suggestion `json:"suggestion,omitempty"`
}

// Suggestion is copyable YAML and where it belongs.
type Suggestion struct {
	Path string `json:"path"`
	// Append is set when the YAML holds entries for the existing updates
	// list rather than a whole file.
	Append bool   `json:"append"`
	YAML   string `json:"yaml"`
}

// skipped are directories whose manifests are fixtures, vendored or
// installed code rather than projects of the repository.
var skipped = map[string]bool{"node_modules": true, "vendor": true, "testdata": true}

// dockerFile is the file name Dependabot's docker support looks for.
var dockerFile = regexp.MustCompile(`(?i)(docker|container)file`)

type key struct{ eco, dir string }

// detect finds the projects in paths, in path order.
func detect(paths []string) ([]key, map[string]bool) {
	files := make(map[string]bool, len(paths))
	for _, p := range paths {
		files[p] = true
	}
	var found []key
	seen := map[key]bool{}
	add := func(eco, dir string) {
		k := key{eco, "/" + strings.Trim(dir, "/")}
		if !seen[k] {
			seen[k] = true
			found = append(found, k)
		}
	}
	for _, p := range paths {
		dir, base := path.Split(p)
		if slices.ContainsFunc(strings.Split(dir, "/"), func(s string) bool { return skipped[s] }) {
			continue
		}
		switch {
		case base == "package.json":
			eco := "npm"
			if files[dir+"bun.lock"] || files[dir+"bun.lockb"] {
				eco = "bun"
			}
			add(eco, dir)
		case base == "go.mod":
			add("gomod", dir)
		case dir == ".github/workflows/" && (path.Ext(base) == ".yml" || path.Ext(base) == ".yaml"):
			add("github-actions", "/")
		case base == "action.yml" || base == "action.yaml":
			add("github-actions", dir)
		case dockerFile.MatchString(base) && !strings.HasSuffix(strings.ToLower(base), ".dockerignore"):
			add("docker", dir)
		}
	}
	return found, files
}

func isJS(eco string) bool { return eco == "npm" || eco == "bun" }

// workspaceRoots are the JavaScript project directories that hold another
// one, the only ones whose workspaces can claim a member.
func workspaceRoots(found []key) []string {
	var roots []string
	for _, a := range found {
		if !isJS(a.eco) {
			continue
		}
		for _, d := range found {
			if isJS(d.eco) && ancestor(a.dir, d.dir) {
				roots = append(roots, a.dir)
				break
			}
		}
	}
	return roots
}

// WorkspaceFiles lists the files an audit of paths reads beyond the
// config: the package.json, and pnpm-workspace.yaml, of each directory
// that could be a workspace root.
func WorkspaceFiles(paths []string) []string {
	found, files := detect(paths)
	var out []string
	for _, dir := range workspaceRoots(found) {
		for _, name := range []string{"package.json", "pnpm-workspace.yaml"} {
			if p := repoPath(dir, name); files[p] {
				out = append(out, p)
			}
		}
	}
	return out
}

func repoPath(dir, name string) string { return strings.TrimPrefix(path.Join(dir, name), "/") }

func ancestor(a, d string) bool {
	return a != d && (a == "/" || strings.HasPrefix(d, a+"/"))
}

// workspaces reads the member patterns of the workspace rooted at dir. ok
// is false when a definition could not be read or parsed.
func workspaces(s Snapshot, dir string) (patterns []string, ok bool) {
	pkg, found := s.Files[repoPath(dir, "package.json")]
	if !found {
		return nil, false
	}
	var manifest struct{ Workspaces json.RawMessage }
	if json.Unmarshal(pkg, &manifest) != nil {
		return nil, false
	}
	if len(manifest.Workspaces) > 0 {
		// npm and yarn take a list; yarn also takes {packages: [...]}.
		var list []string
		var object struct{ Packages []string }
		if json.Unmarshal(manifest.Workspaces, &list) != nil {
			if json.Unmarshal(manifest.Workspaces, &object) != nil {
				return nil, false
			}
			list = object.Packages
		}
		patterns = append(patterns, list...)
	}
	pnpm := repoPath(dir, "pnpm-workspace.yaml")
	if slices.Contains(s.Paths, pnpm) {
		text, found := s.Files[pnpm]
		var w struct{ Packages []string }
		if !found || yaml.Unmarshal(text, &w) != nil {
			return nil, false
		}
		patterns = append(patterns, w.Packages...)
	}
	return patterns, true
}

// claims reports whether patterns, relative to root, include dir. A
// pattern starting with ! excludes what it matches, as pnpm reads it.
func claims(patterns []string, root, dir string) bool {
	rel := strings.TrimPrefix(dir, strings.TrimSuffix(root, "/"))
	in := false
	for _, p := range patterns {
		neg := strings.HasPrefix(p, "!")
		if match(strings.TrimPrefix(strings.TrimPrefix(p, "!"), "."), rel) {
			in = !neg
		}
	}
	return in
}

// match reports whether pattern matches dir, both /-separated: * matches
// within one path segment and ** any number of segments.
// shortcut: no brace or extglob syntax; add it if configs in the wild use it.
func match(pattern, dir string) bool {
	return matchSegments(segments(pattern), segments(dir))
}

func segments(p string) []string {
	p = strings.Trim(path.Clean("/"+p), "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func matchSegments(p, d []string) bool {
	if len(p) == 0 {
		return len(d) == 0
	}
	if p[0] == "**" {
		for i := range len(d) + 1 {
			if matchSegments(p[1:], d[i:]) {
				return true
			}
		}
		return false
	}
	if len(d) == 0 {
		return false
	}
	ok, _ := path.Match(p[0], d[0])
	return ok && matchSegments(p[1:], d[1:])
}

// Rule is one entry of a Dependabot config's updates list.
type Rule struct {
	// Index is the entry's position under updates, as in updates[2].
	Index        int      `yaml:"-"`
	Ecosystem    string   `yaml:"package-ecosystem"`
	Directory    *string  `yaml:"directory"`
	Directories  []string `yaml:"directories"`
	TargetBranch string   `yaml:"target-branch"`
	Limit        *int     `yaml:"open-pull-requests-limit"`
	Ignore       []Ignore `yaml:"ignore"`
	Allow        []Allow  `yaml:"allow"`
}

// Ignore is one entry of a rule's ignore list.
type Ignore struct {
	DependencyName string     `yaml:"dependency-name"`
	Versions       stringList `yaml:"versions"`
	// UpdateTypes are such as version-update:semver-major.
	UpdateTypes stringList `yaml:"update-types"`
}

// Allow is one entry of a rule's allow list.
type Allow struct {
	DependencyName string `yaml:"dependency-name"`
	DependencyType string `yaml:"dependency-type"`
}

// stringList reads a list of strings, or one string as a list of one, as
// configs in the wild write versions both ways.
type stringList []string

func (l *stringList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*l = []string{n.Value}
		return nil
	}
	return n.Decode((*[]string)(l))
}

// parseConfig reads a Dependabot config's version-update rules, refusing
// one Dependabot itself would refuse to run for want of these keys.
func parseConfig(text []byte) ([]Rule, error) {
	var f struct {
		Version *int
		Updates []Rule
	}
	if err := yaml.Unmarshal(text, &f); err != nil {
		return nil, fmt.Errorf("cannot parse: %w", err)
	}
	if f.Version == nil || *f.Version != 2 {
		return nil, fmt.Errorf("version must be 2")
	}
	for i, r := range f.Updates {
		f.Updates[i].Index = i
		switch {
		case r.Ecosystem == "":
			return nil, fmt.Errorf("updates[%d] has no package-ecosystem", i)
		case r.Directory == nil && len(r.Directories) == 0:
			return nil, fmt.Errorf("updates[%d] (%s) has no directory or directories", i, r.Ecosystem)
		case r.Directory != nil && len(r.Directories) > 0:
			return nil, fmt.Errorf("updates[%d] (%s) has both directory and directories", i, r.Ecosystem)
		}
	}
	return f.Updates, nil
}

// applies reports whether r names the directory dir, an exact directory
// or, under directories, a pattern.
func (r Rule) applies(eco, dir string) bool {
	if r.Ecosystem != eco {
		return false
	}
	same := func(a string) bool {
		a = path.Clean("/" + a)
		// Dependabot reads root workflows for either spelling.
		return a == dir || eco == "github-actions" && dir == "/" && a == "/.github/workflows"
	}
	if r.Directory != nil {
		return same(*r.Directory)
	}
	for _, p := range r.Directories {
		if same(p) || match(p, dir) {
			return true
		}
	}
	return false
}

// Audit decides the coverage of each project in s. It fails only for a
// config that cannot be parsed.
func Audit(s Snapshot) (Result, error) {
	var rules []Rule
	if s.ConfigPath != "" {
		var err error
		if rules, err = parseConfig(s.Config); err != nil {
			return Result{}, fmt.Errorf("%s: %w", s.ConfigPath, err)
		}
	}
	found, _ := detect(s.Paths)
	res := Result{Projects: []Project{}, Rules: rules}
	if s.Truncated {
		res.Notes = append(res.Notes, "GitHub listed only part of the files; projects beyond that part were not checked")
	}

	// Fold workspace members into their root; nearest root first.
	roots := workspaceRoots(found)
	// Nearest first: an ancestor's path is always the shorter.
	slices.SortStableFunc(roots, func(a, b string) int { return len(b) - len(a) })
	memberOf := map[key]string{}
	unknown := map[key]string{}
	for _, d := range found {
		if !isJS(d.eco) {
			continue
		}
		for _, a := range roots {
			if !ancestor(a, d.dir) {
				continue
			}
			patterns, ok := workspaces(s, a)
			if !ok {
				unknown[d] = cmp.Or(unknown[d], a)
				continue
			}
			if claims(patterns, a, d.dir) {
				memberOf[d] = a
				break
			}
		}
	}

	index := map[key]int{}
	for _, k := range found {
		if _, ok := memberOf[k]; ok {
			continue
		}
		p := Project{Ecosystem: k.eco, Directory: k.dir}
		p.Coverage, p.Reason, p.Rule = decide(rules, s, k)
		if root, ok := unknown[k]; ok && p.Coverage != Covered {
			p.Coverage = Uncertain
			p.Reason = fmt.Sprintf("may be a workspace member of %s, whose workspace definition could not be read", root)
		}
		index[k] = len(res.Projects)
		res.Projects = append(res.Projects, p)
	}
	for _, k := range found {
		// shortcut: a member of a root that is itself a member is not listed under any row; nested workspaces are rare.
		if root, ok := memberOf[k]; ok {
			for _, eco := range []string{"npm", "bun"} {
				if i, ok := index[key{eco, root}]; ok {
					res.Projects[i].Members = append(res.Projects[i].Members, k.dir)
				}
			}
		}
	}
	slices.SortStableFunc(res.Projects, func(a, b Project) int {
		return cmp.Or(strings.Compare(ecosystemOrder(a.Ecosystem), ecosystemOrder(b.Ecosystem)), strings.Compare(a.Directory, b.Directory))
	})
	res.Suggestion = suggest(s, res.Projects)
	return res, nil
}

// ecosystemOrder lists the package ecosystems before GitHub Actions in
// one directory, as configs usually do.
func ecosystemOrder(eco string) string {
	if eco == "github-actions" {
		return "~"
	}
	return eco
}

// decide returns the project's coverage, and the rule that covers or
// disables it.
func decide(rules []Rule, s Snapshot, k key) (Status, string, *Rule) {
	if s.ConfigPath == "" {
		return Missing, "no Dependabot config", nil
	}
	status, reason := Missing, "no update rule names this directory"
	var found *Rule
	for i, r := range rules {
		if !r.applies(k.eco, k.dir) {
			continue
		}
		switch {
		case r.TargetBranch != "" && r.TargetBranch != s.Branch:
			if status == Missing {
				status, reason = Uncertain, fmt.Sprintf("updates[%d] checks branch %s, not the default branch %s", i, r.TargetBranch, s.Branch)
			}
		case r.Limit != nil && *r.Limit == 0:
			status, reason, found = Disabled, fmt.Sprintf("updates[%d] sets open-pull-requests-limit: 0", i), &rules[i]
		default:
			return Covered, "", &rules[i]
		}
	}
	return status, reason, found
}

// suggest writes YAML for the missing projects, grouped by ecosystem.
func suggest(s Snapshot, projects []Project) *Suggestion {
	type entry struct {
		Ecosystem   string            `yaml:"package-ecosystem"`
		Directory   string            `yaml:"directory,omitempty"`
		Directories []string          `yaml:"directories,omitempty"`
		Schedule    map[string]string `yaml:"schedule"`
	}
	var entries []*entry
	byEco := map[string]*entry{}
	for _, p := range projects {
		if p.Coverage != Missing {
			continue
		}
		e := byEco[p.Ecosystem]
		if e == nil {
			e = &entry{Ecosystem: p.Ecosystem, Schedule: map[string]string{"interval": "weekly"}}
			byEco[p.Ecosystem] = e
			entries = append(entries, e)
		}
		e.Directories = append(e.Directories, p.Directory)
	}
	if len(entries) == 0 {
		return nil
	}
	for _, e := range entries {
		if len(e.Directories) == 1 {
			e.Directory, e.Directories = e.Directories[0], nil
		}
	}
	slices.SortStableFunc(entries, func(a, b *entry) int {
		return strings.Compare(ecosystemOrder(a.Ecosystem), ecosystemOrder(b.Ecosystem))
	})
	var doc any = entries
	sug := &Suggestion{Path: s.ConfigPath, Append: true}
	if s.ConfigPath == "" {
		sug.Path, sug.Append = ".github/dependabot.yml", false
		doc = struct {
			Version int      `yaml:"version"`
			Updates []*entry `yaml:"updates"`
		}{2, entries}
	}
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	_ = enc.Encode(doc) // plain strings and maps cannot fail to encode
	sug.YAML = b.String()
	if sug.Append {
		// Indented to sit under an existing updates key.
		sug.YAML = "  " + strings.ReplaceAll(strings.TrimSuffix(sug.YAML, "\n"), "\n", "\n  ") + "\n"
	}
	return sug
}
