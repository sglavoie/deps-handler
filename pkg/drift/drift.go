// Package drift compares the dependencies of several repositories and
// finds the packages they use at different versions.
package drift

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sglavoie/deps-handler/pkg/github"
)

// Repo is one repository's dependencies, as its SBOM lists them.
type Repo struct {
	Repo     string
	Packages []github.SBOMPackage
}

// Level is how far apart the versions of a package are across repositories.
type Level string

const (
	Major Level = "major"
	Minor Level = "minor"
	Patch Level = "patch"
	// Unordered versions differ but cannot be put in order, such as
	// actions pinned to different commits.
	Unordered Level = "unordered"
	// Aligned is a package every repository uses at the same version.
	Aligned Level = "aligned"
)

func (l Level) rank() int {
	switch l {
	case Major:
		return 0
	case Minor:
		return 1
	case Patch:
		return 2
	case Unordered:
		return 3
	}
	return 4
}

// Version is one version of a package and the repositories that use it.
type Version struct {
	Version string   `json:"version"`
	Repos   []string `json:"repos"`
}

// Package is a package used across repositories.
type Package struct {
	Ecosystem string `json:"ecosystem"`
	Name      string `json:"name"`
	Level     Level  `json:"drift"`
	// Newest is the highest version in use, or empty when the versions
	// cannot be ordered.
	Newest string `json:"newest"`
	// Versions are newest first when they can be ordered, otherwise the
	// most used first.
	Versions []Version `json:"versions"`
	// Repos is how many repositories use the package at any version.
	Repos int `json:"repos"`
	// Behind are the repositories that use an older version than the
	// newest, beside it or not. A repository on a version that cannot be
	// ordered, such as a commit, is not counted.
	Behind []string `json:"behind"`
}

// Options selects the packages Analyze reports.
type Options struct {
	// Transitive includes packages only other packages depend on, and
	// platform-specific npm binaries such as @esbuild/linux-x64, which
	// follow the package that installs them.
	Transitive bool
	// All includes aligned packages.
	All bool
	// MinRepos leaves out packages fewer repositories use; below 1 means 1.
	MinRepos int
	// Ecosystems keeps only packages of these ecosystems.
	Ecosystems []string
	// Packages keeps only packages of these names, each a bare name or
	// ecosystem:name.
	Packages []string
}

var aliases = map[string]string{
	"go":             "golang",
	"actions":        "githubactions",
	"github-actions": "githubactions",
	"pip":            "pypi",
	"python":         "pypi",
	"rubygems":       "gem",
	"ruby":           "gem",
	"rust":           "cargo",
	"php":            "composer",
	"node":           "npm",
	"yarn":           "npm",
	"pnpm":           "npm",
	"dotnet":         "nuget",
}

// Ecosystem is the package URL type an ecosystem name stands for, such as
// golang for go and githubactions for actions.
func Ecosystem(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if a, ok := aliases[n]; ok {
		return a
	}
	return n
}

var pypiSeparators = regexp.MustCompile(`[-_.]+`)

// key identifies a package across repositories: names compare without
// case, and Python's as PEP 503 normalizes them.
func key(eco, name string) string {
	n := strings.ToLower(name)
	if eco == "pypi" {
		n = pypiSeparators.ReplaceAllString(n, "-")
	}
	return eco + "\x00" + n
}

// Analyze groups the packages of repos by version. Repositories are
// reported in the order given; packages from the widest drift down.
func Analyze(repos []Repo, opt Options) []Package {
	ecosystems := map[string]bool{}
	for _, e := range opt.Ecosystems {
		ecosystems[Ecosystem(e)] = true
	}
	type wanted struct{ eco, name string }
	var names []wanted
	for _, p := range opt.Packages {
		eco, name, found := strings.Cut(p, ":")
		if !found {
			eco, name = "", p
		}
		names = append(names, wanted{Ecosystem(eco), strings.TrimSpace(name)})
	}
	match := func(p github.SBOMPackage) bool {
		if len(ecosystems) > 0 && !ecosystems[p.Ecosystem] {
			return false
		}
		if len(names) == 0 {
			return true
		}
		for _, w := range names {
			if (w.eco == "" || w.eco == p.Ecosystem) && key(p.Ecosystem, w.name) == key(p.Ecosystem, p.Name) {
				return true
			}
		}
		return false
	}

	type entry struct {
		pkg      Package
		versions map[string]*Version
		repos    map[string]bool
	}
	byKey := map[string]*entry{}
	var order []string
	for _, r := range repos {
		for _, p := range r.Packages {
			p.Ecosystem = Ecosystem(p.Ecosystem)
			if !opt.Transitive && (!p.Direct || platformBinary(p)) || !match(p) {
				continue
			}
			k := key(p.Ecosystem, p.Name)
			e := byKey[k]
			if e == nil {
				e = &entry{pkg: Package{Ecosystem: p.Ecosystem, Name: p.Name}, versions: map[string]*Version{}, repos: map[string]bool{}}
				byKey[k] = e
				order = append(order, k)
			}
			v := e.versions[p.Version]
			if v == nil {
				v = &Version{Version: p.Version}
				e.versions[p.Version] = v
			}
			if !slices.Contains(v.Repos, r.Repo) {
				v.Repos = append(v.Repos, r.Repo)
			}
			e.repos[r.Repo] = true
		}
	}

	minRepos := max(1, opt.MinRepos)
	out := []Package{}
	for _, k := range order {
		e := byKey[k]
		p := e.pkg
		p.Repos = len(e.repos)
		if p.Repos < minRepos {
			continue
		}
		for _, v := range e.versions {
			p.Versions = append(p.Versions, *v)
		}
		p.Level, p.Newest = classify(p.Ecosystem, p.Versions)
		if p.Level == Aligned && !opt.All {
			continue
		}
		p.Behind = []string{}
		if p.Newest != "" && p.Level != Aligned {
			older := map[string]bool{}
			for _, v := range p.Versions[1:] {
				if _, ok := parseVersion(p.Ecosystem, v.Version); ok {
					for _, r := range v.Repos {
						older[r] = true
					}
				}
			}
			for _, r := range repos {
				if older[r.Repo] && !slices.Contains(p.Behind, r.Repo) {
					p.Behind = append(p.Behind, r.Repo)
				}
			}
		}
		out = append(out, p)
	}
	slices.SortStableFunc(out, func(a, b Package) int {
		return cmp.Or(
			cmp.Compare(a.Level.rank(), b.Level.rank()),
			cmp.Compare(len(b.Behind), len(a.Behind)),
			cmp.Compare(b.Repos, a.Repos),
			cmp.Compare(a.Ecosystem, b.Ecosystem),
			cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
		)
	})
	return out
}

// classify sorts versions in place, the ones that can be ordered first and
// newest first, then the others most used first, and says how far apart
// the ordered ones are. With fewer than two versions that can be ordered,
// several versions are Unordered and have no newest.
func classify(ecosystem string, versions []Version) (Level, string) {
	parsed := make(map[string]version, len(versions))
	orderable := 0
	for _, v := range versions {
		if p, ok := parseVersion(ecosystem, v.Version); ok {
			parsed[v.Version] = p
			orderable++
		}
	}
	slices.SortFunc(versions, func(a, b Version) int {
		pa, oka := parsed[a.Version]
		pb, okb := parsed[b.Version]
		switch {
		case oka && okb:
			return cmp.Or(pb.compare(pa), strings.Compare(a.Version, b.Version))
		case oka != okb:
			if oka {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(len(b.Repos), len(a.Repos)), strings.Compare(a.Version, b.Version))
	})
	if len(versions) == 1 {
		if orderable == 0 {
			return Aligned, ""
		}
		return Aligned, versions[0].Version
	}
	if orderable < 2 {
		return Unordered, ""
	}
	newest := versions[0].Version
	hi, lo := parsed[newest], parsed[versions[orderable-1].Version]
	switch {
	case hi.part(0) != lo.part(0):
		return Major, newest
	case hi.part(1) != lo.part(1):
		return Minor, newest
	}
	return Patch, newest
}

// platformOS and platformArch name the parts of a platform-specific npm
// binary, as in @esbuild/linux-x64 or lightningcss-darwin-arm64.
var (
	platformOS   = regexp.MustCompile(`(^|[-./])(darwin|linux|linuxmusl|win32|windows|freebsd|openbsd|netbsd|sunos|aix|android|openharmony)([-.]|$)`)
	platformArch = regexp.MustCompile(`(^|[-.])(x64|x86|arm|arm64|ia32|ppc64|ppc64le|s390x|riscv64|loong64|mips64el|universal|gnu|musl|msvc|gnueabihf|eabi)([-.]|$)`)
)

// platformBinary reports whether p is an npm package holding one
// platform's build of another, which moves in step with it.
func platformBinary(p github.SBOMPackage) bool {
	if p.Ecosystem != "npm" {
		return false
	}
	name := strings.ToLower(p.Name)
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	loc := platformOS.FindStringIndex(name)
	return loc != nil && platformArch.MatchString(name[loc[1]-1:])
}

// version is a dotted version number with optional pre- and post-releases.
type version struct {
	nums []int
	pre  string
	post int // -1 when absent; .post0 follows the base release.
}

// versionPattern accepts 1, 1.2, 1.2.3.4, trailing wildcards (4.*.*, as
// GitHub records an action pinned to v4), and pre-release and build
// suffixes, as semver (1.0.0-rc.1) and Python (21.10b0) write them, after
// a supported prefix.
var versionPattern = regexp.MustCompile(`^(\d+(?:\.\d+)*)(?:\.[*xX])*(?:[-.]?([A-Za-z][0-9A-Za-z.-]*|-[0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]*)?$`)

var commit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Separate the Python prerelease stage and serial so the dotted version
// comparator orders rc.10 after rc.2. Keep any post/dev/local suffix.
var pythonPreRelease = regexp.MustCompile(`(?i)^(\d+(?:\.\d+)*)[-_.]?(alpha|beta|preview|pre|rc|[abc])(?:[-_.]?(\d+))?((?:[-_.+]|post|dev|rev|r).*)?$`)

// Python allows a post-release after a final or pre-release, written
// .postN, -N, or with the legacy rev and r spellings.
var pythonPostRelease = regexp.MustCompile(`(?i)^(\d+(?:\.\d+)*(?:(?:[ab]|rc)\.\d+)?)(?:-(\d+)|[-_.]?(?:post|rev|r)[-_.]?(\d*))(?:\+[a-z0-9]+(?:[-_.][a-z0-9]+)*)?$`)

func parseVersion(ecosystem, s string) (version, bool) {
	if commit.MatchString(s) {
		return version{}, false
	}
	// Keep inequality bounds out of the ordering: the bound is not the version in use.
	t := strings.TrimLeft(strings.TrimSpace(s), "^~= v")
	v := version{post: -1}
	if ecosystem == "pypi" {
		if pre := pythonPreRelease.FindStringSubmatch(t); pre != nil {
			stage := strings.ToLower(pre[2])
			switch stage {
			case "alpha":
				stage = "a"
			case "beta":
				stage = "b"
			case "preview", "pre", "c":
				stage = "rc"
			}
			serial, err := strconv.Atoi(cmp.Or(pre[3], "0"))
			if err != nil {
				return version{}, false
			}
			t = pre[1] + stage + "." + strconv.Itoa(serial) + pre[4]
		}
		if post := pythonPostRelease.FindStringSubmatch(t); post != nil {
			n, err := strconv.Atoi(cmp.Or(post[2], post[3], "0"))
			if err != nil {
				return version{}, false
			}
			t, v.post = post[1], n
		}
	}
	m := versionPattern.FindStringSubmatch(t)
	if m == nil {
		return version{}, false
	}
	for _, part := range strings.Split(m[1], ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return version{}, false
		}
		v.nums = append(v.nums, n)
	}
	v.pre = strings.TrimPrefix(m[2], "-")
	return v, true
}

func (v version) part(i int) int {
	if i < len(v.nums) {
		return v.nums[i]
	}
	return 0
}

// compare orders the release numbers first, then the pre-release, then
// any Python post-release of that same version.
func (v version) compare(o version) int {
	for i := range max(len(v.nums), len(o.nums)) {
		if c := cmp.Compare(v.part(i), o.part(i)); c != 0 {
			return c
		}
	}
	switch {
	case v.pre == o.pre:
		return cmp.Compare(v.post, o.post)
	case v.pre == "":
		return 1
	case o.pre == "":
		return -1
	}
	a, b := strings.Split(v.pre, "."), strings.Split(o.pre, ".")
	for i := range min(len(a), len(b)) {
		x, xerr := strconv.Atoi(a[i])
		y, yerr := strconv.Atoi(b[i])
		var c int
		switch {
		case xerr == nil && yerr == nil:
			c = cmp.Compare(x, y)
		case xerr == nil:
			c = -1
		case yerr == nil:
			c = 1
		default:
			c = strings.Compare(a[i], b[i])
		}
		if c != 0 {
			return c
		}
	}
	return cmp.Compare(len(a), len(b))
}
