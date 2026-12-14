package demo

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sglavoie/deps-handler/pkg/github"
)

// Repositories is the demo's file trees, as coverage reads them: each
// fictional acme repository's files, with the text of those it reads.
type Repositories struct{}

const weekly = "\n    schedule:\n      interval: weekly"

var trees = map[string]map[string]string{
	// An independent admin app beside a workspace the root's rule covers.
	"acme/storefront": {
		".github/dependabot.yml":       "version: 2\nupdates:\n  - package-ecosystem: npm\n    directory: /" + weekly + "\n",
		".github/workflows/ci.yml":     "",
		"package.json":                 `{"name": "storefront", "workspaces": ["packages/*"], "dependencies": {"axios": "^1.7.7", "lodash": "^4.17.20"}, "devDependencies": {"typescript": "~5.6.3", "vite": "^6.0.3"}}`,
		"package-lock.json":            "",
		"packages/ui/package.json":     `{"name": "@acme/ui"}`,
		"apps/admin/package.json":      `{"name": "admin", "dependencies": {"react": "18.3.1"}}`,
		"apps/admin/package-lock.json": "",
	},
	// A Docker rule aimed at a release branch only, and React majors ignored.
	"acme/billing": {
		".github/dependabot.yml": "version: 2\nupdates:\n  - package-ecosystem: npm\n    directory: /" + weekly +
			"\n    ignore:\n      - dependency-name: react\n        update-types: [\"version-update:semver-major\"]" +
			"\n  - package-ecosystem: docker\n    directory: /\n    target-branch: release" + weekly +
			"\n  - package-ecosystem: github-actions\n    directory: /" + weekly + "\n",
		".github/workflows/ci.yml": "",
		"Dockerfile":               "",
		"package.json":             `{"name": "billing"}`,
	},
	// Patterns cover the services; a tools module was added later.
	"acme/gateway": {
		".github/dependabot.yaml": "version: 2\nupdates:\n  - package-ecosystem: gomod\n    directories: [\"/\", \"/services/*\"]" + weekly +
			"\n  - package-ecosystem: docker\n    directories: [\"/**\"]" + weekly +
			"\n  - package-ecosystem: github-actions\n    directory: /" + weekly + "\n",
		".github/workflows/ci.yml":   "",
		"go.mod":                     "",
		"services/auth/go.mod":       "",
		"services/auth/Dockerfile":   "",
		"services/edge/go.mod":       "",
		"services/edge/Dockerfile":   "",
		"tools/go.mod":               "",
		"internal/x/testdata/go.mod": "",
	},
	// No config at all.
	"acme/search": {
		".github/workflows/ci.yml": "",
		"go.mod":                   "",
		"Dockerfile":               "",
	},
	// npm version updates turned off on purpose.
	"acme/docs": {
		".github/dependabot.yml": "version: 2\nupdates:\n  - package-ecosystem: npm\n    directory: /\n    open-pull-requests-limit: 0" + weekly +
			"\n  - package-ecosystem: github-actions\n    directory: /" + weekly + "\n",
		".github/workflows/pages.yml": "",
		"package.json":                `{"name": "docs"}`,
	},
}

func (Repositories) DefaultTree(ctx context.Context, owner, name string) (*github.Tree, error) {
	if !pause(ctx, 200*time.Millisecond) {
		return nil, ctx.Err()
	}
	files, ok := trees[owner+"/"+name]
	if !ok {
		return nil, fmt.Errorf("%s/%s: not found, or not visible to this login", owner, name)
	}
	t := &github.Tree{Branch: "main"}
	for p := range files {
		t.Paths = append(t.Paths, p)
	}
	slices.Sort(t.Paths)
	return t, nil
}

func (Repositories) FileText(_ context.Context, owner, name, path string) ([]byte, error) {
	text, ok := trees[owner+"/"+name][path]
	if !ok {
		return nil, nil
	}
	return []byte(text), nil
}
