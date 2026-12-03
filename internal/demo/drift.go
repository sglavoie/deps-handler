package demo

import (
	"context"
	"fmt"
	"time"

	"github.com/sglavoie/deps-handler/pkg/github"
)

// Dependencies is the demo's dependency graph: what each fictional acme
// repository's SBOM lists, drifting in every way drift tells apart.
type Dependencies struct{}

func graphDep(eco, name, version string) github.SBOMPackage {
	return github.SBOMPackage{Ecosystem: eco, Name: name, Version: version, Direct: true}
}

var graphs = map[string][]github.SBOMPackage{
	"acme/storefront": {
		graphDep("npm", "react", "18.3.1"), graphDep("npm", "typescript", "5.6.3"), graphDep("npm", "eslint", "9.14.0"),
		graphDep("npm", "axios", "1.7.7"), graphDep("npm", "lodash", "4.17.20"), graphDep("npm", "vite", "6.0.3"),
		graphDep("npm", "@esbuild/linux-x64", "0.24.0"),
		graphDep("githubactions", "actions/checkout", "4.*.*"), graphDep("githubactions", "actions/setup-node", "4.*.*"),
		{Ecosystem: "npm", Name: "tslib", Version: "2.6.3"},
	},
	"acme/billing": {
		graphDep("npm", "react", "17.0.2"), graphDep("npm", "typescript", "5.6.3"), graphDep("npm", "stripe", "17.2.0"),
		graphDep("npm", "axios", "1.8.2"), graphDep("npm", "lodash", "4.17.21"),
		graphDep("githubactions", "actions/checkout", "3.*.*"), graphDep("githubactions", "actions/setup-node", "11bd71901bbe5b1630ceea73d27597364c9af683"),
		{Ecosystem: "npm", Name: "tslib", Version: "2.8.1"},
	},
	"acme/gateway": {
		graphDep("golang", "golang.org/x/net", "v0.31.0"), graphDep("golang", "github.com/spf13/cobra", "v1.8.1"),
		graphDep("golang", "google.golang.org/grpc", "v1.68.0"),
		graphDep("githubactions", "actions/checkout", "4.*.*"), graphDep("githubactions", "actions/setup-go", "5.*.*"),
	},
	"acme/search": {
		graphDep("golang", "golang.org/x/net", "v0.28.0"), graphDep("golang", "github.com/spf13/cobra", "v1.8.1"),
		graphDep("golang", "google.golang.org/grpc", "v1.66.2"),
		graphDep("githubactions", "actions/checkout", "4.*.*"), graphDep("githubactions", "actions/setup-go", "41dfa10bad2bb2ae585af6ee5bb4d7d973ad74ed"),
	},
	"acme/docs": {
		graphDep("npm", "react", "19.0.0"), graphDep("npm", "typescript", "5.7.2"), graphDep("npm", "vite", "6.0.5"),
		graphDep("pypi", "mkdocs-material", "9.5.47"),
		graphDep("githubactions", "actions/checkout", "4.*.*"), graphDep("githubactions", "actions/setup-node", "4.*.*"),
	},
}

func (Dependencies) SBOM(ctx context.Context, owner, name string) (*github.SBOM, error) {
	if !pause(ctx, 300*time.Millisecond) {
		return nil, ctx.Err()
	}
	pkgs, ok := graphs[owner+"/"+name]
	if !ok {
		return nil, fmt.Errorf("%s/%s: generate SBOM: HTTP 404: Not Found (is the dependency graph enabled?)", owner, name)
	}
	return &github.SBOM{Created: time.Now(), Packages: append([]github.SBOMPackage(nil), pkgs...)}, nil
}
