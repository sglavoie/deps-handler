package runner

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sglavoie/deps-handler/internal/testutil"
	"github.com/sglavoie/deps-handler/pkg/github"
	"github.com/sglavoie/deps-handler/pkg/policy"
	"github.com/sglavoie/deps-handler/pkg/review"
)

// npmPR is a green PR of number updating name from one version to to.
func npmPR(number int, name, from, to, kind string) github.PullRequest {
	pr := testutil.PR(number)
	pr.HeadRef = "dependabot/npm_and_yarn/" + name + "-" + to
	pr.Commits[0].Message = fmt.Sprintf("bump\n\n---\nupdated-dependencies:\n- dependency-name: %s\n  dependency-version: %s\n  dependency-previous-version: %s\n  dependency-type: direct:development\n  update-type: version-update:semver-%s\n...\n", name, to, from, kind)
	return pr
}

func TestHeldUpdateIsNeitherReviewedNorMergedWhileOthersMerge(t *testing.T) {
	held := npmPR(1, "typescript", "4.9.5", "5.8.0", "major")
	behind := npmPR(3, "typescript", "5.7.2", "5.8.0", "minor")
	behind.MergeState = "BEHIND"
	c := &fakeClient{repo: testutil.Repo(held, npmPR(2, "eslint", "9.1.0", "9.2.0", "minor"), behind)}
	rv := &fakeReviewer{}
	r := reviewRunner(c, rv, true)
	// An approval cached by an earlier run must not merge it either.
	cache, err := review.OpenCache(t.TempDir() + "/verdicts.json")
	if err != nil {
		t.Fatal(err)
	}
	d := policy.Evaluate(c.repo, repoCfg.Policy, "me", nil)[0]
	if err := cache.Put(review.NewRequest(repoCfg, d).Key(), held.HeadOID, "claude", policy.Verdict{Approved: true}); err != nil {
		t.Fatal(err)
	}
	r.Verdicts = cache
	r.Holds = []policy.Hold{{Ecosystem: "npm", Name: "typescript", Version: "5.8.0", Reason: "Breaks typechecking", Expires: testutil.Fetched.Add(time.Hour)}}

	res := r.RunRepo(context.Background(), repoCfg)
	if res.Failed() || !slices.Equal(c.merges, []int{2}) || len(rv.calls) != 0 || len(c.comments) != 0 {
		t.Fatalf("merges %v, reviews %v, comments %v, result %+v", c.merges, rv.calls, c.comments, res)
	}
	// Evaluated again after the merge, both are still held.
	for _, d := range res.Decisions {
		if d.Action != policy.ActionSkip || d.Hold == nil || d.Verdict != nil {
			t.Errorf("#%d: %s %q, hold %v, verdict %v", d.Number, d.Action, d.Reason, d.Hold, d.Verdict)
		}
	}

	// Lifted, the same PRs move under the normal policy.
	r.Holds = nil
	c.merges = nil
	res = r.RunRepo(context.Background(), repoCfg)
	if res.Failed() || !slices.Equal(c.merges, []int{1}) || len(c.comments[3]) == 0 {
		t.Fatalf("after unhold: merges %v, comments %v, result %+v", c.merges, c.comments, res)
	}
}
