package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"
)

// DependencyClient reads what GitHub's dependency graph knows about a
// repository's default branch.
type DependencyClient interface {
	SBOM(ctx context.Context, owner, name string) (*SBOM, error)
}

// SBOM is the part of a repository's software bill of materials that
// deps-handler reads: the packages it depends on, without the repository's
// own package.
type SBOM struct {
	// Created is when GitHub generated the document.
	Created time.Time `json:"created"`
	// Repository is set when GitHub answered for a repository of another
	// name, as it does for one that was renamed or transferred.
	Repository string        `json:"repository,omitempty"`
	Packages   []SBOMPackage `json:"packages"`
}

// SBOMPackage is one package of a repository's dependency graph.
type SBOMPackage struct {
	// Ecosystem is the package URL type, such as npm, golang, pypi or
	// githubactions.
	Ecosystem string `json:"ecosystem"`
	Name      string `json:"name"`
	// Version is as the graph records it: an exact version for a lockfile,
	// a commit for an action pinned by one, or a range for a manifest
	// without a lockfile.
	Version string `json:"version"`
	// Direct is a package the repository itself depends on, rather than
	// one only another package pulls in. GitHub distinguishes these for
	// some ecosystems only; for the others every package is direct.
	Direct bool `json:"direct"`
}

// NewDependencyClient builds a github.com client from the gh CLI's stored
// credentials or GH_TOKEN, as New does.
func NewDependencyClient() (DependencyClient, error) {
	opts, err := githubComOptions()
	if err != nil {
		return nil, err
	}
	c, err := newClient(opts)
	if err != nil {
		return nil, fmt.Errorf("github auth (run `gh auth login`): %w", err)
	}
	return c, nil
}

// MaxSBOMBytes caps a downloaded SBOM. A large monorepo's runs to a few
// megabytes.
const MaxSBOMBytes = 64 << 20

// sbomWait bounds how long one repository's report may take to generate,
// and sbomSleep waits between polls; tests replace both.
var (
	sbomWait  = 3 * time.Minute
	sbomSleep = Sleep
)

// SBOM generates the repository's SBOM and reads it. GitHub builds the
// report asynchronously: the generate request returns the URL to poll,
// which redirects to a short-lived download once the report is ready. The
// download gets no GitHub credentials, and its signed URL never appears in
// an error.
//
// GitHub limits SBOM generation separately from the rest of the API (100
// reports an hour at the time of writing): a refused request is reported
// as a rate limit, which RateLimited recognizes.
func (c *client) SBOM(ctx context.Context, owner, name string) (*SBOM, error) {
	if _, _, err := ParseRepository(owner + "/" + name); err != nil {
		return nil, err
	}
	repo := owner + "/" + name
	resp, err := c.rest.RequestWithContext(ctx, "GET", fmt.Sprintf("repos/%s/%s/dependency-graph/sbom/generate-report", owner, name), nil)
	if err != nil {
		return nil, fmt.Errorf("%s: generate SBOM: %w", repo, sbomError(err))
	}
	var generated struct {
		URL string `json:"sbom_url"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	if err != nil || json.Unmarshal(data, &generated) != nil {
		return nil, fmt.Errorf("%s: generate SBOM: unreadable response", repo)
	}
	report, actual, err := sbomReportURL(generated.URL)
	if err != nil {
		return nil, fmt.Errorf("%s: generate SBOM: %w", repo, err)
	}
	data, err = c.fetchSBOM(ctx, report)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", repo, err)
	}
	sbom, err := ParseSBOM(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", repo, err)
	}
	if !strings.EqualFold(actual, repo) {
		sbom.Repository = actual
	}
	return sbom, nil
}

// sbomError explains the refusals the dependency graph is known for.
func sbomError(err error) error {
	he, ok := errors.AsType[*api.HTTPError](err)
	if !ok {
		return err
	}
	if _, limited := RateLimited(err); limited {
		return err
	}
	switch he.StatusCode {
	case http.StatusNotFound, http.StatusForbidden:
		return fmt.Errorf("%w (is the dependency graph enabled? Settings → Advanced Security → Dependency graph)", err)
	}
	return err
}

var sbomReportPath = regexp.MustCompile(`^/repos/([^/]+)/([^/]+)/dependency-graph/sbom/fetch-report/([0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12})$`)

// sbomReportURL accepts only a fetch-report URL of the API, so the token
// that polls it goes nowhere else, and returns the repository it names:
// for a renamed or transferred repository, GitHub names the new one.
func sbomReportURL(raw string) (report, repo string, err error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "api.github.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", "", errors.New("unexpected report URL")
	}
	m := sbomReportPath.FindStringSubmatch(u.Path)
	if m == nil {
		return "", "", errors.New("unexpected report URL")
	}
	repo = m[1] + "/" + m[2]
	if _, _, err := ParseRepository(repo); err != nil {
		return "", "", errors.New("unexpected report URL")
	}
	return "https://api.github.com" + u.Path, repo, nil
}

// fetchSBOM polls the report until GitHub redirects to its download, and
// reads that.
func (c *client) fetchSBOM(ctx context.Context, report string) ([]byte, error) {
	if c.artifactDownload == nil {
		return nil, errors.New("SBOM download client unavailable")
	}
	var waited time.Duration
	for {
		data, wait, err := c.fetchSBOMOnce(ctx, report)
		if err != nil || wait == 0 {
			return data, err
		}
		if waited += wait; waited > sbomWait {
			return nil, fmt.Errorf("SBOM not ready after %s", sbomWait)
		}
		if err := sbomSleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// fetchSBOMOnce returns the report, or how long to wait before asking
// again while GitHub is still generating it.
func (c *client) fetchSBOMOnce(ctx context.Context, report string) ([]byte, time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", report, nil)
	if err != nil {
		return nil, 0, errors.New("invalid SBOM report request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.artifactDownload.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		// The error may quote the signed download URL: say nothing of it.
		return nil, 0, errors.New("SBOM download failed")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusAccepted:
		wait := 2 * time.Second
		if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-Poll-Interval"))); err == nil && s > 0 {
			wait = min(time.Duration(s)*time.Second, 15*time.Second)
		}
		return nil, wait, nil
	case http.StatusOK:
	default:
		return nil, 0, fmt.Errorf("SBOM download failed (HTTP %d)", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxSBOMBytes+1))
	if err != nil {
		return nil, 0, errors.New("SBOM download interrupted")
	}
	if len(data) > MaxSBOMBytes {
		return nil, 0, fmt.Errorf("SBOM exceeds %d MiB", MaxSBOMBytes>>20)
	}
	return data, 0, nil
}

// ParseSBOM reads the packages of an SPDX JSON document as GitHub's
// dependency graph exports it, bare or wrapped in an "sbom" object. The
// documents it describes (the repository itself) are left out; a package
// they depend on directly is Direct. When the document records no direct
// dependencies at all, every package is taken as direct.
func ParseSBOM(data []byte) (*SBOM, error) {
	type pkg struct {
		SPDXID       string `json:"SPDXID"`
		Name         string `json:"name"`
		VersionInfo  string `json:"versionInfo"`
		ExternalRefs []struct {
			Type    string `json:"referenceType"`
			Locator string `json:"referenceLocator"`
		} `json:"externalRefs"`
	}
	type doc struct {
		CreationInfo *struct {
			Created string `json:"created"`
		} `json:"creationInfo"`
		Packages      []pkg `json:"packages"`
		Relationships []struct {
			Type    string `json:"relationshipType"`
			From    string `json:"spdxElementId"`
			Related string `json:"relatedSpdxElement"`
		} `json:"relationships"`
	}
	data = bytes.TrimSpace(data)
	var wrapped struct {
		SBOM *json.RawMessage `json:"sbom"`
	}
	if json.Unmarshal(data, &wrapped) == nil && wrapped.SBOM != nil {
		data = *wrapped.SBOM
	}
	var d doc
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, errors.New("SBOM is not valid SPDX JSON")
	}
	if d.Packages == nil {
		return nil, errors.New("SBOM lists no packages field")
	}
	roots, direct := map[string]bool{}, map[string]bool{}
	for _, r := range d.Relationships {
		if r.Type == "DESCRIBES" {
			roots[r.Related] = true
		}
	}
	for _, r := range d.Relationships {
		if r.Type == "DEPENDS_ON" && roots[r.From] {
			direct[r.Related] = true
		}
	}
	out := &SBOM{Packages: []SBOMPackage{}}
	if d.CreationInfo != nil {
		out.Created, _ = time.Parse(time.RFC3339, d.CreationInfo.Created)
	}
	for _, p := range d.Packages {
		if roots[p.SPDXID] {
			continue
		}
		var parsed SBOMPackage
		ok := false
		for _, ref := range p.ExternalRefs {
			if ref.Type == "purl" {
				if parsed, ok = ParsePURL(ref.Locator); ok {
					break
				}
			}
		}
		if !ok {
			// No package URL: GitHub's older names read "ecosystem:name".
			eco, name, found := strings.Cut(p.Name, ":")
			if !found || eco == "" || name == "" {
				continue
			}
			parsed = SBOMPackage{Ecosystem: strings.ToLower(eco), Name: name}
		}
		if parsed.Ecosystem == "github" {
			continue // a repository, as the document's own
		}
		if parsed.Version == "" {
			parsed.Version = strings.TrimSpace(p.VersionInfo)
		}
		if parsed.Version == "" || parsed.Version == "NOASSERTION" {
			continue
		}
		parsed.Direct = len(direct) == 0 || direct[p.SPDXID]
		out.Packages = append(out.Packages, parsed)
	}
	return out, nil
}

// ParsePURL reads the ecosystem, name and version of a package URL such as
// pkg:npm/%40babel/core@7.26.0 or pkg:golang/github.com/spf13/cobra@v1.10.2.
// Qualifiers and subpath are ignored.
func ParsePURL(purl string) (SBOMPackage, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(purl), "pkg:")
	if !ok {
		return SBOMPackage{}, false
	}
	rest = strings.TrimLeft(rest, "/")
	if i := strings.IndexByte(rest, '#'); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.IndexByte(rest, '?'); i >= 0 {
		rest = rest[:i]
	}
	typ, path, ok := strings.Cut(rest, "/")
	if !ok || typ == "" || path == "" {
		return SBOMPackage{}, false
	}
	version := ""
	// An unescaped @ opening a segment is an npm scope, not a version.
	if i := strings.LastIndexByte(path, '@'); i > 0 && path[i-1] != '/' {
		path, version = path[:i], path[i+1:]
	}
	segments := strings.Split(strings.Trim(path, "/"), "/")
	for i, s := range segments {
		decoded, err := url.PathUnescape(s)
		if err != nil {
			return SBOMPackage{}, false
		}
		segments[i] = decoded
	}
	name := strings.Join(segments, "/")
	if v, err := url.PathUnescape(version); err == nil {
		version = v
	}
	if name == "" {
		return SBOMPackage{}, false
	}
	return SBOMPackage{Ecosystem: strings.ToLower(typ), Name: name, Version: version}, true
}
