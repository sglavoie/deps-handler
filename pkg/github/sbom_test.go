package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"
)

// sbomDoc is shaped like GitHub's export: the repository's own package is
// what the document DESCRIBES, and its DEPENDS_ON edges mark the direct
// dependencies.
const sbomDoc = `{
 "spdxVersion": "SPDX-2.3", "SPDXID": "SPDXRef-DOCUMENT",
 "creationInfo": {"created": "2026-12-03T18:30:55Z", "creators": ["Tool: GitHub.com-Dependency-Graph"]},
 "packages": [
  {"SPDXID": "SPDXRef-root", "name": "com.github.o/r", "versionInfo": "main",
   "externalRefs": [{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": "pkg:github/o/r@main"}]},
  {"SPDXID": "SPDXRef-cobra", "name": "github.com/spf13/cobra", "versionInfo": "v1.10.2",
   "externalRefs": [{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": "pkg:golang/github.com/spf13/cobra@v1.10.2"}]},
  {"SPDXID": "SPDXRef-pflag", "name": "github.com/spf13/pflag", "versionInfo": "v1.0.10",
   "externalRefs": [{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": "pkg:golang/github.com/spf13/pflag@v1.0.10"}]},
  {"SPDXID": "SPDXRef-babel", "name": "@babel/core", "versionInfo": "7.26.0",
   "externalRefs": [{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": "pkg:npm/%40babel/core@7.26.0"}]},
  {"SPDXID": "SPDXRef-old", "name": "pip:requests", "versionInfo": "2.31.0"},
  {"SPDXID": "SPDXRef-none", "name": "mystery", "versionInfo": "1.0"},
  {"SPDXID": "SPDXRef-noversion", "name": "npm:ghost", "versionInfo": "NOASSERTION"}
 ],
 "relationships": [
  {"relationshipType": "DESCRIBES", "spdxElementId": "SPDXRef-DOCUMENT", "relatedSpdxElement": "SPDXRef-root"},
  {"relationshipType": "DEPENDS_ON", "spdxElementId": "SPDXRef-root", "relatedSpdxElement": "SPDXRef-cobra"},
  {"relationshipType": "DEPENDS_ON", "spdxElementId": "SPDXRef-root", "relatedSpdxElement": "SPDXRef-babel"},
  {"relationshipType": "DEPENDS_ON", "spdxElementId": "SPDXRef-root", "relatedSpdxElement": "SPDXRef-old"},
  {"relationshipType": "DEPENDS_ON", "spdxElementId": "SPDXRef-cobra", "relatedSpdxElement": "SPDXRef-pflag"}
 ]
}`

func TestParseSBOM(t *testing.T) {
	for name, doc := range map[string]string{"bare": sbomDoc, "wrapped": `{"sbom": ` + sbomDoc + `}`} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseSBOM([]byte(doc))
			if err != nil {
				t.Fatal(err)
			}
			want := []SBOMPackage{
				{Ecosystem: "golang", Name: "github.com/spf13/cobra", Version: "v1.10.2", Direct: true},
				{Ecosystem: "golang", Name: "github.com/spf13/pflag", Version: "v1.0.10"},
				{Ecosystem: "npm", Name: "@babel/core", Version: "7.26.0", Direct: true},
				{Ecosystem: "pip", Name: "requests", Version: "2.31.0", Direct: true},
			}
			if len(got.Packages) != len(want) {
				t.Fatalf("packages = %+v", got.Packages)
			}
			for i := range want {
				if got.Packages[i] != want[i] {
					t.Errorf("package %d = %+v, want %+v", i, got.Packages[i], want[i])
				}
			}
			if !got.Created.Equal(time.Date(2026, 12, 3, 18, 30, 55, 0, time.UTC)) {
				t.Errorf("created = %v", got.Created)
			}
		})
	}
}

func TestParseSBOMWithoutDirectEdgesTakesAllAsDirect(t *testing.T) {
	doc := `{"packages": [{"SPDXID": "a", "name": "x", "externalRefs": [{"referenceType": "purl", "referenceLocator": "pkg:npm/x@1.0.0"}]}], "relationships": []}`
	got, err := ParseSBOM([]byte(doc))
	if err != nil || len(got.Packages) != 1 || !got.Packages[0].Direct {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, bad := range []string{"", "[]", "not json", `{"relationships": []}`} {
		if _, err := ParseSBOM([]byte(bad)); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestParsePURL(t *testing.T) {
	for in, want := range map[string]SBOMPackage{
		"pkg:npm/%40babel/core@7.26.0":                          {Ecosystem: "npm", Name: "@babel/core", Version: "7.26.0"},
		"pkg:npm/@types/node@22.1.0":                            {Ecosystem: "npm", Name: "@types/node", Version: "22.1.0"},
		"pkg:npm/@types/node":                                   {Ecosystem: "npm", Name: "@types/node"},
		"pkg:golang/github.com/spf13/cobra@v1.10.2":             {Ecosystem: "golang", Name: "github.com/spf13/cobra", Version: "v1.10.2"},
		"pkg:PyPI/Django@5.1?repository_url=x#sub/path":         {Ecosystem: "pypi", Name: "Django", Version: "5.1"},
		"pkg:githubactions/actions/checkout@4.%2A.%2A":          {Ecosystem: "githubactions", Name: "actions/checkout", Version: "4.*.*"},
		"pkg:maven/org.apache.commons/commons-lang3@3.17.0":     {Ecosystem: "maven", Name: "org.apache.commons/commons-lang3", Version: "3.17.0"},
		"pkg:docker/library/node@sha256%3Aabc?tag=20":           {Ecosystem: "docker", Name: "library/node", Version: "sha256:abc"},
		"pkg://npm/left-pad@1.3.0":                              {Ecosystem: "npm", Name: "left-pad", Version: "1.3.0"},
		"pkg:githubactions/actions/setup-go@d8cbb8045d7f43706b": {Ecosystem: "githubactions", Name: "actions/setup-go", Version: "d8cbb8045d7f43706b"},
	} {
		got, ok := ParsePURL(in)
		if !ok || got != want {
			t.Errorf("ParsePURL(%q) = %+v, %v; want %+v", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "npm/x@1", "pkg:", "pkg:npm", "pkg:npm/", "pkg:npm/%zz@1"} {
		if got, ok := ParsePURL(bad); ok {
			t.Errorf("ParsePURL(%q) = %+v", bad, got)
		}
	}
}

func TestSBOMReportURL(t *testing.T) {
	const id = "6f326282-c15e-4c71-a21d-b80645830f34"
	report, repo, err := sbomReportURL("https://api.github.com/repos/o/new-name/dependency-graph/sbom/fetch-report/" + id)
	if err != nil || repo != "o/new-name" || report != "https://api.github.com/repos/o/new-name/dependency-graph/sbom/fetch-report/"+id {
		t.Fatalf("got %q, %q, %v", report, repo, err)
	}
	for _, bad := range []string{
		"",
		"http://api.github.com/repos/o/r/dependency-graph/sbom/fetch-report/" + id,
		"https://evil.example/repos/o/r/dependency-graph/sbom/fetch-report/" + id,
		"https://user@api.github.com/repos/o/r/dependency-graph/sbom/fetch-report/" + id,
		"https://api.github.com/repos/o/r/dependency-graph/sbom/fetch-report/" + id + "?x=1",
		"https://api.github.com/repos/o/r/dependency-graph/sbom/fetch-report/not-a-uuid",
		"https://api.github.com/repos/o/r/contents/secret",
		"https://api.github.com/repos/o/r/x/dependency-graph/sbom/fetch-report/" + id,
	} {
		if _, _, err := sbomReportURL(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// sbomRoutes answers the SBOM flow and records what each host was sent.
type sbomRoutes struct {
	mu       sync.Mutex
	generate func() *http.Response
	pending  int // 202 answers before the report redirects
	auth     map[string]string
	polls    int
}

const sbomID = "6f326282-c15e-4c71-a21d-b80645830f34"

func (r *sbomRoutes) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.auth[req.URL.Host] = req.Header.Get("Authorization")
	var resp *http.Response
	switch {
	case strings.EqualFold(req.URL.Path, "/repos/o/r/dependency-graph/sbom/generate-report"):
		resp = r.generate()
	case req.URL.Path == "/repos/o/r/dependency-graph/sbom/fetch-report/"+sbomID:
		r.polls++
		if r.polls <= r.pending {
			resp = reply(202, "")
			resp.Header.Set("X-Poll-Interval", "1")
		} else {
			resp = reply(302, "")
			resp.Header.Set("Location", "https://dgp.blob.core.windows.net/sbom-reports/x.json?sig=secret")
		}
	case req.URL.Host == "dgp.blob.core.windows.net":
		resp = reply(200, sbomDoc)
	default:
		resp = reply(404, `{"message": "Not Found"}`)
	}
	resp.Request = req
	return resp, nil
}

// answer replays a response whose body can be read again on every call.
func answer(r *http.Response) func() *http.Response {
	body, _ := io.ReadAll(r.Body)
	return func() *http.Response {
		resp := reply(r.StatusCode, string(body))
		for k, v := range r.Header {
			resp.Header[k] = v
		}
		return resp
	}
}

func sbomClient(t *testing.T, rt *sbomRoutes) *client {
	t.Helper()
	c := restClient(t, rt)
	// As the real client: authenticated for the API host alone.
	download, err := api.NewHTTPClient(api.ClientOptions{Host: "github.com", AuthToken: "x", Transport: rt, CheckRedirect: artifactRedirect})
	if err != nil {
		t.Fatal(err)
	}
	c.artifactDownload = download
	oldSleep, oldWait := sbomSleep, sbomWait
	t.Cleanup(func() { sbomSleep, sbomWait = oldSleep, oldWait })
	sbomSleep = func(context.Context, time.Duration) error { return nil }
	return c
}

func TestSBOMPollsReportAndDownloadsWithoutCredentials(t *testing.T) {
	rt := &sbomRoutes{auth: map[string]string{}, pending: 2,
		generate: answer(reply(201, `{"sbom_url": "https://api.github.com/repos/o/r/dependency-graph/sbom/fetch-report/`+sbomID+`"}`))}
	got, err := sbomClient(t, rt).SBOM(context.Background(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Packages) != 4 || got.Repository != "" || rt.polls != 3 {
		t.Fatalf("got %+v after %d polls", got, rt.polls)
	}
	if rt.auth["api.github.com"] == "" {
		t.Error("the report poll should be authenticated")
	}
	if a := rt.auth["dgp.blob.core.windows.net"]; a != "" {
		t.Errorf("the storage download received credentials: %q", a)
	}
}

func TestSBOMReportsRenameAndRefusals(t *testing.T) {
	rt := &sbomRoutes{auth: map[string]string{},
		generate: answer(reply(201, `{"sbom_url": "https://api.github.com/repos/o/r/dependency-graph/sbom/fetch-report/`+sbomID+`"}`))}
	// GitHub answers a renamed repository's request with the new name.
	c := sbomClient(t, rt)
	if got, err := c.SBOM(context.Background(), "o", "R"); err != nil || got.Repository != "" {
		t.Errorf("a case difference is no rename: %+v, %v", got, err)
	}

	rt.generate = answer(reply(201, `{"sbom_url": "https://api.github.com/repos/o/elsewhere/dependency-graph/sbom/fetch-report/`+sbomID+`"}`))
	if _, err := c.SBOM(context.Background(), "o", "r"); err == nil || !strings.Contains(err.Error(), "SBOM download failed") {
		// The fake answers only o/r's report: o/elsewhere 404s, proving
		// the poll follows the URL GitHub gave.
		t.Errorf("err = %v", err)
	}

	rt.generate = answer(reply(201, `{"sbom_url": "https://evil.example/steal"}`))
	if _, err := c.SBOM(context.Background(), "o", "r"); err == nil || !strings.Contains(err.Error(), "unexpected report URL") {
		t.Errorf("err = %v", err)
	}
	if _, ok := rt.auth["evil.example"]; ok {
		t.Error("polled a foreign host")
	}

	rt.generate = answer(reply(404, `{"message": "Not Found"}`))
	if _, err := c.SBOM(context.Background(), "o", "r"); err == nil || !strings.Contains(err.Error(), "dependency graph enabled") {
		t.Errorf("err = %v", err)
	}

	rt.generate = func() *http.Response {
		limited := reply(403, `{"message": "API rate limit exceeded"}`)
		limited.Header.Set("X-Ratelimit-Remaining", "0")
		limited.Header.Set("X-Ratelimit-Reset", "9999999999")
		return limited
	}
	_, err := c.SBOM(context.Background(), "o", "r")
	if _, ok := RateLimited(err); !ok || strings.Contains(err.Error(), "dependency graph enabled") {
		t.Errorf("rate limit not recognized: %v", err)
	}
}

func TestSBOMGivesUpOnSlowReport(t *testing.T) {
	rt := &sbomRoutes{auth: map[string]string{}, pending: 1000,
		generate: answer(reply(201, `{"sbom_url": "https://api.github.com/repos/o/r/dependency-graph/sbom/fetch-report/`+sbomID+`"}`))}
	c := sbomClient(t, rt)
	sbomWait = 3 * time.Second // three polls at the advertised 1s interval
	_, err := c.SBOM(context.Background(), "o", "r")
	if err == nil || !strings.Contains(err.Error(), "not ready") || rt.polls != 4 {
		t.Fatalf("err = %v after %d polls", err, rt.polls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sbomSleep = Sleep
	sbomWait = time.Minute
	if _, err := c.SBOM(ctx, "o", "r"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	if _, err := c.SBOM(context.Background(), "o", "bad name"); err == nil {
		t.Error("invalid repository accepted")
	}
}
