package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// The shared command waits on a file so even a slow host exercises the
// same two speculative opportunities. Count shell launches, not claims.
func TestCostlySharedComparison(t *testing.T) {
	url := pgtest.URL(t)
	for _, tc := range []struct {
		name  string
		split bool
		cost  int
		want  int
	}{
		{"clean-off", false, 0, 9},
		{"clean-front", false, 2, 9},
		{"clean-second", false, 3, 9},
		{"split-off", true, 0, 13},
		{"split-front", true, 2, 11},
		{"split-second", true, 3, 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			root := t.TempDir()
			p, key := laneProject(t, root, 3, "")
			p.ReleaseStrategy, p.MaxBatchSize = "adaptive", 2
			p.Review = strings.ReplaceAll(p.Review, "sleep 0.3", "true")
			p.Validate = strings.ReplaceAll(p.Validate, "sleep 0.3", "true")
			p.Live = strings.ReplaceAll(p.Live, "sleep 0.1", "true")
			logs := queueLogs{root}
			entered, release := filepath.Join(root, "entered"), filepath.Join(root, "release")
			p.TestRunner = `echo "launch $MW_ID $MW_REVISION" >> ` + shquote(logs.write()) + `
if [ -n "${MW_GROUP-}" ]; then
  touch ` + shquote(entered) + `
  while [ ! -f ` + shquote(release) + ` ]; do sleep .02; done
  exit ` + fmt.Sprint(map[bool]int{true: 1, false: 0}[tc.split]) + `
fi`
			t.Setenv("MW_COSTLY_TEST_PATH", "")
			s, err := ledger.Open(ctx, url, key)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			s.SetLanes(3)
			var ids []int64
			for i := range 10 {
				w, err := s.CreateBrief(ctx, ledger.Brief{Title: fmt.Sprint("item ", i), Criteria: "independent", Solo: i >= 2})
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, w.ID)
			}
			if tc.cost != 0 {
				s.CostlyPath = fmt.Sprintf("change-%d.txt", ids[tc.cost])
			}
			pass := func(id int64) {
				t.Helper()
				r, err := p.Automatic(ctx, s, id)
				if err != nil || r.Outcome != "passed" {
					t.Fatal(id, err, r)
				}
			}
			for _, id := range ids[:9] {
				pass(id)
			}
			start := time.Now()
			done := make(chan error, 1)
			go func() {
				r, err := p.Automatic(ctx, s, ids[0])
				if err == nil && (tc.split && r.Outcome != "isolate" || !tc.split && r.Outcome != "passed") {
					err = fmt.Errorf("shared result %+v", r)
				}
				done <- err
			}()
			defer func() { _ = os.WriteFile(release, nil, 0600) }()
			for {
				if _, err := os.Stat(entered); err == nil {
					break
				}
				select {
				case err := <-done:
					t.Fatal("shared command did not start", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(10 * time.Millisecond):
				}
			}
			for i := 2; i <= 3; i++ {
				if tc.cost != 0 && i >= tc.cost {
					if _, err := p.Automatic(ctx, s, ids[i]); !errors.Is(err, ledger.ErrBusy) {
						t.Fatal("expected ordered wait", i, err)
					}
					continue
				}
				pass(ids[i])
			}
			if tc.cost != 0 {
				w, err := s.Preview(ctx, ids[tc.cost])
				if err != nil || w.Stage != "queued" || w.Owner != "" || w.Candidate != "" || w.CostBlocker == 0 || w.Retries+w.Failures+w.Recoveries != 0 {
					t.Fatal("charged or leased wait", err, w)
				}
				st, err := s.State(ctx)
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, q := range st.Queue {
					if q.WorkID == w.ID && q.Reason == "costly-shared" && q.Blocker == w.CostBlocker {
						found = true
					}
				}
				if !found || countLines(t, logs, "launch", w.ID) != 0 {
					t.Fatal("missing wait or premature launch", st.Queue)
				}
			}
			pass(ids[9]) // An unrelated Builder still runs during the wait.
			if err := os.WriteFile(release, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			runToLive(t, ctx, s, p)
			launches, _ := line(t, logs, "launch")
			if len(launches) != tc.want {
				t.Fatalf("got %d launches, want %d: %v", len(launches), tc.want, launches)
			}
			for _, id := range ids {
				w, err := s.Preview(ctx, id)
				if err != nil || w.Stage != "live" || w.Candidate == "" || w.Failures+w.Retries+w.Recoveries+w.Conflicts != 0 {
					t.Fatal(id, err, w)
				}
				for _, stage := range []string{"build", "review", "validate", "live"} {
					if countLines(t, logs, stage, id) != 1 {
						t.Fatal("missing or repeated gate", id, stage)
					}
				}
				rev, err := os.ReadFile(filepath.Join(root, "deployed", w.Candidate, "rev"))
				if err != nil || strings.TrimSpace(string(rev)) != w.Candidate {
					t.Fatal("unproven deployment", id, err)
				}
				if landed, err := gitops.Landed(ctx, p.Repo, w.Candidate); err != nil || !landed {
					t.Fatal("candidate missing from main", id, err)
				}
			}
			t.Logf("10 live, %d verification commands, %s", len(launches), time.Since(start))
		})
	}
}
