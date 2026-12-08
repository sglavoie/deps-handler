package drift

import (
	"reflect"
	"testing"

	"github.com/sglavoie/deps-handler/pkg/github"
)

func pkg(eco, name, version string) github.SBOMPackage {
	return github.SBOMPackage{Ecosystem: eco, Name: name, Version: version, Direct: true}
}

func find(t *testing.T, ps []Package, name string) Package {
	t.Helper()
	for _, p := range ps {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("%s not reported in %+v", name, ps)
	return Package{}
}

func TestAnalyzeRanksWidestDriftFirst(t *testing.T) {
	repos := []Repo{
		{"o/a", []github.SBOMPackage{pkg("npm", "react", "18.3.1"), pkg("npm", "lodash", "4.17.21"), pkg("npm", "axios", "1.8.2"), pkg("npm", "left-pad", "1.3.0")}},
		{"o/b", []github.SBOMPackage{pkg("npm", "react", "19.1.0"), pkg("npm", "lodash", "4.17.20"), pkg("npm", "axios", "1.7.7"), pkg("npm", "left-pad", "1.3.0")}},
		{"o/c", []github.SBOMPackage{pkg("npm", "react", "17.0.2"), pkg("npm", "solo", "1.0.0")}},
	}
	got := Analyze(repos, Options{MinRepos: 2})
	var names []string
	for _, p := range got {
		names = append(names, p.Name)
	}
	if want := []string{"react", "axios", "lodash"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("order = %v, want %v (aligned left-pad and single-repo solo left out)", names, want)
	}
	react := got[0]
	if react.Level != Major || react.Newest != "19.1.0" || react.Repos != 3 {
		t.Fatalf("react = %+v", react)
	}
	if !reflect.DeepEqual(react.Behind, []string{"o/a", "o/c"}) {
		t.Errorf("behind = %v, want config order", react.Behind)
	}
	if v := react.Versions; v[0].Version != "19.1.0" || v[1].Version != "18.3.1" || v[2].Version != "17.0.2" {
		t.Errorf("versions not newest first: %+v", v)
	}
	if got[1].Level != Minor || got[2].Level != Patch {
		t.Errorf("levels = %s, %s", got[1].Level, got[2].Level)
	}

	all := Analyze(repos, Options{MinRepos: 2, All: true})
	if lp := find(t, all, "left-pad"); lp.Level != Aligned || lp.Newest != "1.3.0" || len(lp.Behind) != 0 {
		t.Errorf("left-pad = %+v", lp)
	}
	if one := Analyze(repos, Options{All: true}); len(one) != 5 {
		t.Errorf("MinRepos 0 should mean 1: %d packages", len(one))
	}
}

func TestAnalyzeCountsRepoWithOldAndNewVersionsAsBehind(t *testing.T) {
	got := Analyze([]Repo{
		{"o/a", []github.SBOMPackage{pkg("pypi", "rich", "14.3.3"), pkg("pypi", "rich", "13.9.4")}},
		{"o/b", []github.SBOMPackage{pkg("pypi", "rich", "14.3.3")}},
	}, Options{MinRepos: 2})
	if len(got) != 1 || !reflect.DeepEqual(got[0].Behind, []string{"o/a"}) || got[0].Repos != 2 {
		t.Fatalf("got %+v", got)
	}
}

func TestAnalyzeGroupsEcosystemAliases(t *testing.T) {
	repos := []Repo{
		{"acme/web", []github.SBOMPackage{pkg("pip", "requests", "2.31.0")}},
		{"acme/api", []github.SBOMPackage{pkg("pypi", "requests", "2.32.0")}},
	}
	for _, opt := range []Options{
		{MinRepos: 2},
		{MinRepos: 2, Ecosystems: []string{"python"}, Packages: []string{"pypi:requests"}},
	} {
		got := Analyze(repos, opt)
		if len(got) != 1 {
			t.Errorf("options %+v: want one requests package, got %+v", opt, got)
			continue
		}
		p := got[0]
		if p.Ecosystem != "pypi" || p.Repos != 2 || p.Level != Minor || p.Newest != "2.32.0" || !reflect.DeepEqual(p.Behind, []string{"acme/web"}) {
			t.Errorf("options %+v: unexpected drift report %+v", opt, p)
		}
	}
}

func TestAnalyzePreAndPostReleaseOrder(t *testing.T) {
	for _, tc := range []struct{ ecosystem, older, newer string }{
		{"pypi", "2.0rc2", "2.0rc10"},
		{"pypi", "2.0a2", "2.0alpha10"},
		{"pypi", "2.0beta2", "2.0b10"},
		{"pypi", "2.0preview2.post1", "2.0RC_10"},
		{"pypi", "2.0rc1.post5", "2.0rc-2"},
		{"pypi", "2.0rc2.dev1", "2.0rc10"},
		{"pypi", "2.0rc", "2.0rc0.post1"},
		{"npm", "2.0.0-rc10", "2.0.0-rc2"},
		{"pypi", "2.9.0", "2.9.0.post0"},
		{"pypi", "2.9.0.post2", "2.9.0.post10"},
		{"pypi", "2.9.0-2", "2.9.0rev10"},
		{"pypi", "2.9.0.post10", "2.9.1"},
		{"pypi", "2.9.0rc1", "2.9.0rc1.post0"},
		{"pypi", "2.9.0rc1.post0", "2.9.0"},
		{"npm", "2.9.0-post0", "2.9.0"},
	} {
		repos := []Repo{
			{"o/older", []github.SBOMPackage{pkg(tc.ecosystem, "example", tc.older)}},
			{"o/newer", []github.SBOMPackage{pkg(tc.ecosystem, "example", tc.newer)}},
		}
		p := find(t, Analyze(repos, Options{MinRepos: 2}), "example")
		if p.Level != Patch || p.Newest != tc.newer || !reflect.DeepEqual(p.Behind, []string{"o/older"}) {
			t.Errorf("%s %s vs %s: drift %s, newest %s, behind %v", tc.ecosystem, tc.older, tc.newer, p.Level, p.Newest, p.Behind)
		}
	}
}

func TestAnalyzeInequalityRanges(t *testing.T) {
	for _, tc := range []struct {
		versions []string
		level    Level
		newest   string
		behind   []string
	}{
		{[]string{"<18.0.0", ">=18.0.0"}, Unordered, "", []string{}},
		{[]string{"<=18.0.0", ">17.0.0"}, Unordered, "", []string{}},
		{[]string{">=18.0.0", ">=18.0.0"}, Aligned, "", []string{}},
		{[]string{"17.0.2", "18.0.0", "<20.0.0"}, Major, "18.0.0", []string{"acme/legacy"}},
	} {
		names := []string{"acme/legacy", "acme/current", "acme/manifest"}
		var repos []Repo
		for i, v := range tc.versions {
			repos = append(repos, Repo{names[i], []github.SBOMPackage{pkg("npm", "react", v)}})
		}
		p := find(t, Analyze(repos, Options{All: true, MinRepos: 2}), "react")
		if p.Level != tc.level || p.Newest != tc.newest || !reflect.DeepEqual(p.Behind, tc.behind) {
			t.Errorf("%v: got drift %s, newest %q, behind %v; want %s, %q, %v",
				tc.versions, p.Level, p.Newest, p.Behind, tc.level, tc.newest, tc.behind)
		}
	}
}

func TestAnalyzeOrdersVersionsAroundCommits(t *testing.T) {
	sha1 := "3d3c42e5aac5ba805825da76410c181273ba90b1"
	sha2 := "34e114876b0b11c390a56381ad16ebd13914f8d5"
	repos := []Repo{
		{"o/a", []github.SBOMPackage{pkg("githubactions", "actions/checkout", "7.*.*")}},
		{"o/b", []github.SBOMPackage{pkg("githubactions", "actions/checkout", "6.*.*")}},
		{"o/c", []github.SBOMPackage{pkg("githubactions", "actions/checkout", sha1)}},
		{"o/d", []github.SBOMPackage{pkg("githubactions", "actions/checkout", sha1)}},
		{"o/e", []github.SBOMPackage{pkg("githubactions", "actions/setup-go", sha1)}},
		{"o/f", []github.SBOMPackage{pkg("githubactions", "actions/setup-go", sha2)}},
		{"o/g", []github.SBOMPackage{pkg("githubactions", "actions/cache", "4.*.*")}},
		{"o/h", []github.SBOMPackage{pkg("githubactions", "actions/cache", sha2)}},
	}
	got := Analyze(repos, Options{MinRepos: 2})
	co := find(t, got, "actions/checkout")
	if co.Level != Major || co.Newest != "7.*.*" || !reflect.DeepEqual(co.Behind, []string{"o/b"}) {
		t.Errorf("checkout = %+v; commits are neither newest nor behind", co)
	}
	if co.Versions[2].Version != sha1 {
		t.Errorf("commits should follow the ordered versions: %+v", co.Versions)
	}
	for _, name := range []string{"actions/setup-go", "actions/cache"} {
		if p := find(t, got, name); p.Level != Unordered || p.Newest != "" || len(p.Behind) != 0 {
			t.Errorf("%s = %+v", name, p)
		}
	}
	if got[len(got)-1].Level != Unordered {
		t.Errorf("unordered packages should come last: %+v", got)
	}
}

func TestAnalyzeFilters(t *testing.T) {
	repos := []Repo{
		{"o/a", []github.SBOMPackage{
			pkg("npm", "react", "18.0.0"), pkg("golang", "golang.org/x/net", "v0.30.0"), pkg("pypi", "Typing_Extensions", "4.8.0"),
			{Ecosystem: "npm", Name: "tslib", Version: "2.6.0"}, // transitive
			pkg("npm", "@esbuild/linux-x64", "0.27.0"), pkg("npm", "lightningcss-darwin-arm64", "1.32.0"), pkg("npm", "darwin-tools", "1.0.0"),
		}},
		{"o/b", []github.SBOMPackage{
			pkg("npm", "react", "19.0.0"), pkg("golang", "golang.org/x/net", "v0.31.0"), pkg("pypi", "typing.extensions", "4.9.0"),
			{Ecosystem: "npm", Name: "tslib", Version: "2.8.0"},
			pkg("npm", "@esbuild/linux-x64", "0.28.0"), pkg("npm", "lightningcss-darwin-arm64", "1.33.0"), pkg("npm", "darwin-tools", "2.0.0"),
		}},
	}
	names := func(ps []Package) map[string]bool {
		m := map[string]bool{}
		for _, p := range ps {
			m[p.Ecosystem+":"+p.Name] = true
		}
		return m
	}
	direct := names(Analyze(repos, Options{MinRepos: 2}))
	for _, hidden := range []string{"npm:tslib", "npm:@esbuild/linux-x64", "npm:lightningcss-darwin-arm64"} {
		if direct[hidden] {
			t.Errorf("%s shown without --transitive", hidden)
		}
	}
	if !direct["npm:darwin-tools"] || !direct["pypi:Typing_Extensions"] {
		t.Errorf("direct = %v; a name with only an OS word is no platform binary, and PyPI names normalize", direct)
	}
	all := names(Analyze(repos, Options{MinRepos: 2, Transitive: true}))
	if !all["npm:tslib"] || !all["npm:@esbuild/linux-x64"] {
		t.Errorf("transitive = %v", all)
	}
	if got := names(Analyze(repos, Options{Ecosystems: []string{"go"}})); len(got) != 1 || !got["golang:golang.org/x/net"] {
		t.Errorf("--ecosystem go = %v", got)
	}
	if got := names(Analyze(repos, Options{Packages: []string{"REACT", "go:golang.org/x/net", "pypi:typing-extensions", "npm:golang.org/x/net"}})); len(got) != 3 {
		t.Errorf("--package = %v", got)
	}
}

func TestVersionOrder(t *testing.T) {
	ordered := []string{"0.0.0-20230129092748-24d4a6f8daec", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "v1.0.1", "^1.2", "1.10.0", "21.10b0", "21.10", "23.10.1"}
	for i := 1; i < len(ordered); i++ {
		a, oka := parseVersion("", ordered[i-1])
		b, okb := parseVersion("", ordered[i])
		if !oka || !okb || a.compare(b) >= 0 {
			t.Errorf("%s should sort below %s (parsed %v %v)", ordered[i-1], ordered[i], oka, okb)
		}
	}
	for _, bad := range []string{"3d3c42e5aac5ba805825da76410c181273ba90b1", "main", "", "latest", ">= 1.0, < 2.0"} {
		if _, ok := parseVersion("", bad); ok {
			t.Errorf("%q parsed as a version", bad)
		}
	}
	short, _ := parseVersion("", "1.2")
	full, _ := parseVersion("", "1.2.0")
	if short.compare(full) != 0 {
		t.Error("missing parts should count as zero")
	}
}

func TestEcosystemAliases(t *testing.T) {
	for in, want := range map[string]string{"go": "golang", "Actions": "githubactions", "pip": "pypi", "npm": "npm", " cargo ": "cargo"} {
		if got := Ecosystem(in); got != want {
			t.Errorf("Ecosystem(%q) = %q, want %q", in, got, want)
		}
	}
}
