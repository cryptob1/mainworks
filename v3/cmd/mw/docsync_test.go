package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/docsync"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
	"mainworks.local/v3/internal/runner"

	"github.com/jackc/pgx/v5"
)

// docSyncBareRepo builds a bound bare repository with the given committed
// files, like every installation binds.
func docSyncBareRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	work := t.TempDir()
	git := func(dir string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.invalid"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	git(work, "init", "-q", "-b", "main", ".")
	for name, body := range files {
		path := filepath.Join(work, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(work, "add", ".")
	git(work, "commit", "-qm", "seed")
	bare := filepath.Join(t.TempDir(), "repo.git")
	git(t.TempDir(), "clone", "-q", "--bare", work, bare)
	return bare
}

func docSyncBoundProject(t *testing.T, ctx context.Context, db, repo string, guidance []string) string {
	t.Helper()
	p := runner.Project{Repo: repo, Seconds: 600, Guidance: guidance,
		Builder: "exit 0", TestRunner: "exit 0", Review: "exit 0", Validate: "exit 0", Deploy: "exit 0", Live: "exit 0"}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "project.json")
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, key, err := runner.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ledger.Open(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Bind(ctx, repo); err != nil {
		t.Fatal(err)
	}
	return path
}

// docSyncFixture wires MW_PROJECT and MW_DOCS_SYNC_FILE to one installation
// with the given repository files and returns the loaded project.
func docSyncFixture(t *testing.T, db string, files map[string]string, guidance []string) runner.Project {
	t.Helper()
	repo := docSyncBareRepo(t, files)
	path := docSyncBoundProject(t, t.Context(), db, repo, guidance)
	t.Setenv("MW_PROJECT", path)
	t.Setenv("MW_DOCS_SYNC_FILE", filepath.Join(t.TempDir(), "docsync.json"))
	t.Setenv("MW_DOCS_SYNC_DIR", "")
	p, _, err := runner.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func docSyncRun(t *testing.T, ctx context.Context, s *ledger.Store, p runner.Project) string {
	t.Helper()
	var out strings.Builder
	if err := docSyncStart(ctx, s, p, &out); err != nil {
		t.Fatalf("docSyncStart: %v: %s", err, out.String())
	}
	return out.String()
}

func docSyncStore(t *testing.T, ctx context.Context, db string) *ledger.Store {
	t.Helper()
	_, key, err := runner.Load(os.Getenv("MW_PROJECT"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := ledger.Open(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// The offline fresh-install and upgrade matrix: nothing present, all
// present, one over its limit, a root PRODUCT.md already shared, a second
// start with an unfinished item, an operator opt-out and a repository with
// no main yet. Every case runs against real PostgreSQL and real bare
// repositories, reads Git only and files at most one item.
func TestDocSyncFreshInstallMatrix(t *testing.T) {
	db := pgtest.URL(t)
	ctx := t.Context()
	const agents = "Read docs/product.md, docs/DESIGN.md and docs/SECURITY.md and keep them current.\n"
	const claude = "Read AGENTS.md first.\n"

	t.Run("nothing present files exactly one item", func(t *testing.T) {
		p := docSyncFixture(t, db, map[string]string{"README.md": "# Fresh\n"}, nil)
		s := docSyncStore(t, ctx, db)
		out := docSyncRun(t, ctx, s, p)
		if !strings.Contains(out, "Filed work #") || !strings.Contains(out, "docs/DESIGN.md") {
			t.Fatalf("first start output %q", out)
		}
		if !strings.Contains(out, "first Coordinator start") {
			t.Fatalf("the first start does not say so: %q", out)
		}
		if !strings.Contains(out, "CLAUDE.md") {
			t.Fatalf("the missing one-line CLAUDE.md is not named: %q", out)
		}
		st := loadDocSyncState(docSyncFile())
		if st.Item == 0 {
			t.Fatal("no item recorded")
		}
		// The second start on the same day and release is gated: it files no
		// second item and prints nothing.
		out = docSyncRun(t, ctx, s, p)
		if out != "" {
			t.Fatalf("second same-day start output %q", out)
		}
		// The filed item carries the standard criteria.
		w, err := s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, work := range w.Work {
			if work.ID == st.Item {
				for _, want := range []string{"Open questions for the owner", "Never move, rename or replace", "repository test"} {
					if !strings.Contains(work.Criteria, want) {
						t.Fatalf("criteria lacks %q: %s", want, work.Criteria)
					}
				}
			}
		}
	})

	t.Run("one over its limit", func(t *testing.T) {
		p := docSyncFixture(t, db, map[string]string{
			"AGENTS.md": agents, "docs/product.md": "P\n", "docs/DESIGN.md": "D\n",
			"docs/SECURITY.md": strings.Repeat("line\n", docsync.GeneralLimit+1),
		}, nil)
		s := docSyncStore(t, ctx, db)
		out := docSyncRun(t, ctx, s, p)
		if !strings.Contains(out, "121 lines") || !strings.Contains(out, "Security") {
			t.Fatalf("over-limit output %q", out)
		}
	})

	t.Run("all present files nothing", func(t *testing.T) {
		p := docSyncFixture(t, db, map[string]string{
			"AGENTS.md": agents, "CLAUDE.md": claude, "docs/product.md": "P\n", "docs/DESIGN.md": "D\n", "docs/SECURITY.md": "S\n",
		}, nil)
		s := docSyncStore(t, ctx, db)
		out := docSyncRun(t, ctx, s, p)
		if !strings.Contains(out, "all four present") || strings.Contains(out, "Filed") {
			t.Fatalf("all-present output %q", out)
		}
	})

	t.Run("root PRODUCT.md already shared", func(t *testing.T) {
		// AGENTS.md names the product document where it really is.
		rootAgents := strings.ReplaceAll(agents, "docs/product.md", "PRODUCT.md")
		p := docSyncFixture(t, db, map[string]string{
			"AGENTS.md": rootAgents, "CLAUDE.md": claude, "PRODUCT.md": "P\n", "docs/DESIGN.md": "D\n", "docs/SECURITY.md": "S\n",
		}, []string{"PRODUCT.md"})
		s := docSyncStore(t, ctx, db)
		out := docSyncRun(t, ctx, s, p)
		if strings.Contains(out, "Filed") || strings.Contains(out, "missing") {
			t.Fatalf("shared PRODUCT.md filed anyway: %q", out)
		}
		// The existing owner document is never moved or renamed: the status
		// view reports it where it is.
		stdout := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		errCh := make(chan error, 1)
		go func() { errCh <- docSyncStatus(ctx, p); w.Close() }()
		data, _ := io.ReadAll(r)
		r.Close()
		os.Stdout = stdout
		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
		status := string(data)
		for _, want := range []string{"PRODUCT.md", "present, 1/120 lines"} {
			if !strings.Contains(status, want) {
				t.Fatalf("status output %q lacks %q", status, want)
			}
		}
		if strings.Contains(status, "docs/product.md") {
			t.Fatalf("status names the canonical path instead of PRODUCT.md: %q", status)
		}
	})

	t.Run("operator opt-out and opt-in", func(t *testing.T) {
		p := docSyncFixture(t, db, map[string]string{"README.md": "# Opt\n"}, nil)
		s := docSyncStore(t, ctx, db)
		docSyncRun(t, ctx, s, p)
		st := loadDocSyncState(docSyncFile())
		if err := docSyncOptOut(true); err != nil {
			t.Fatal(err)
		}
		if err := docSyncOptOut(true); err == nil {
			t.Fatal("double opt-out accepted")
		}
		// After the opt-out no start files anything, even on a new day and a
		// new release.
		st2 := loadDocSyncState(docSyncFile())
		st2.Day, st2.Version = "2000-01-01", "old-release"
		if err := saveDocSyncState(docSyncFile(), st2); err != nil {
			t.Fatal(err)
		}
		out := docSyncRun(t, ctx, s, p)
		// The opted-out start is silent and files nothing.
		if out != "" || strings.Contains(out, "Filed") {
			t.Fatalf("opted-out start output %q", out)
		}
		for _, w := range func() []ledger.Work { stt, _ := s.State(ctx); return stt.Work }() {
			if w.ID != st.Item {
				t.Fatalf("unexpected work filed after the opt-out: %+v", w)
			}
		}
		if err := docSyncOptOut(false); err != nil {
			t.Fatal(err)
		}
		// Opting back in never files a duplicate while the first item is
		// still open in the ledger.
		out = docSyncRun(t, ctx, s, p)
		if !strings.Contains(out, "is still open") || strings.Contains(out, "Filed work #") {
			t.Fatalf("opt-in filed a duplicate item: %q", out)
		}
		state, err := s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(state.Work); n != 1 {
			t.Fatalf("expected exactly one work item in the ledger, got %d", n)
		}
	})

	// The recorded item is resolved against the ledger: on a new day or a
	// new release, while the item is still open, a start files no second
	// item, and a concurrent start loses the lock and files nothing.
	t.Run("second start with an unfinished item", func(t *testing.T) {
		p := docSyncFixture(t, db, map[string]string{"README.md": "# Second\n"}, nil)
		s := docSyncStore(t, ctx, db)
		out := docSyncRun(t, ctx, s, p)
		if !strings.Contains(out, "Filed work #") {
			t.Fatalf("first start output %q", out)
		}
		st := loadDocSyncState(docSyncFile())
		// Simulate the next day and the next release.
		st.Day, st.Version = "2000-01-01", "old-release"
		if err := saveDocSyncState(docSyncFile(), st); err != nil {
			t.Fatal(err)
		}
		out = docSyncRun(t, ctx, s, p)
		if !strings.Contains(out, "is still open") || strings.Contains(out, "Filed") {
			t.Fatalf("next-day start with an open item %q", out)
		}
		state, err := s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(state.Work); n != 1 {
			t.Fatalf("expected exactly one work item in the ledger, got %d", n)
		}
		// A Coordinator start that loses the lock to an already-running one
		// skips the check and files nothing.
		held, err := docSyncLock(docSyncFile())
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		var buf strings.Builder
		if err := docSyncStart(ctx, s, p, &buf); err != nil {
			t.Fatal(err, buf.String())
		}
		if !strings.Contains(buf.String(), "skipped, another Coordinator start") {
			t.Fatalf("locked-out start output %q", buf.String())
		}
	})

	// The filed item sitting at the released stage is still unfinished: a
	// new day and a new release file no second item while the live check is
	// outstanding.
	t.Run("item at released is still unfinished", func(t *testing.T) {
		p := docSyncFixture(t, db, map[string]string{"README.md": "# Rel\n"}, nil)
		s := docSyncStore(t, ctx, db)
		out := docSyncRun(t, ctx, s, p)
		if !strings.Contains(out, "Filed work #") {
			t.Fatalf("first start output %q", out)
		}
		st := loadDocSyncState(docSyncFile())
		// The item is built and released but its live check is outstanding.
		conn, err := pgx.Connect(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = conn.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{stage}','"released"') WHERE id=$1`, st.Item); err != nil {
			t.Fatal(err)
		}
		conn.Close(ctx)
		// Simulate the next day and the next release.
		st.Day, st.Version = "2000-01-01", "old-release"
		if err = saveDocSyncState(docSyncFile(), st); err != nil {
			t.Fatal(err)
		}
		out = docSyncRun(t, ctx, s, p)
		if !strings.Contains(out, "is still open") || strings.Contains(out, "Filed") {
			t.Fatalf("start with the item at released %q", out)
		}
		state, err := s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(state.Work); n != 1 {
			t.Fatalf("expected exactly one work item, got %d", n)
		}
	})

	t.Run("repository with no main yet", func(t *testing.T) {
		bare := filepath.Join(t.TempDir(), "repo.git")
		git := exec.Command("git", "init", "-q", "--bare", bare)
		if out, err := git.CombinedOutput(); err != nil {
			t.Fatalf("git init: %s", out)
		}
		path := docSyncBoundProject(t, ctx, db, bare, nil)
		t.Setenv("MW_PROJECT", path)
		t.Setenv("MW_DOCS_SYNC_FILE", filepath.Join(t.TempDir(), "docsync.json"))
		p, _, err := runner.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		s := docSyncStore(t, ctx, db)
		out := docSyncRun(t, ctx, s, p)
		if strings.Contains(out, "Filed") || !strings.Contains(out, "skipped") {
			t.Fatalf("no-main output %q", out)
		}
		if st := loadDocSyncState(docSyncFile()); st.Item != 0 {
			t.Fatalf("item filed without main: %+v", st)
		}
	})
}

// The item resolution is decided from real ledger work rows: a closed item
// that delivered nothing records the opt-out, a closed item that delivered
// the documents does not, and no open item is found after either.
// An operator who closes the filed item as not wanted records the opt-out;
// `mw docs opt-in` must be able to reverse exactly that: the next start no
// longer reports the opt-out and files a new item.
func TestDocSyncOptInReversesClosureOptOut(t *testing.T) {
	db := pgtest.URL(t)
	ctx := t.Context()
	p := docSyncFixture(t, db, map[string]string{"README.md": "# Optin\n"}, nil)
	s := docSyncStore(t, ctx, db)
	out := docSyncRun(t, ctx, s, p)
	if !strings.Contains(out, "Filed work #") {
		t.Fatalf("first start output %q", out)
	}
	st := loadDocSyncState(docSyncFile())
	// The operator closes the filed item as not wanted, in the real ledger.
	conn, err := pgx.Connect(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{stage}','"archived"') WHERE id=$1`, st.Item); err != nil {
		t.Fatal(err)
	}
	conn.Close(ctx)
	// The next start records the closure as the opt-out.
	st.Day, st.Version = "2000-01-01", "old-release"
	if err = saveDocSyncState(docSyncFile(), st); err != nil {
		t.Fatal(err)
	}
	out = docSyncRun(t, ctx, s, p)
	if !strings.Contains(out, "not wanted") || strings.Contains(out, "Filed") {
		t.Fatalf("closure did not record the opt-out: %q", out)
	}
	// The operator asks again: the opt-in must cancel the recorded closure.
	if err = docSyncOptOut(false); err != nil {
		t.Fatal(err)
	}
	st = loadDocSyncState(docSyncFile())
	if st.NotWanted || st.Item != 0 {
		t.Fatalf("opt-in left NotWanted or the closed item recorded: %+v", st)
	}
	out = docSyncRun(t, ctx, s, p)
	if !strings.Contains(out, "Filed work #") || strings.Contains(out, "not wanted") {
		t.Fatalf("opt-in did not reverse the closure-recorded opt-out: %q", out)
	}
	state, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(state.Work); n != 2 {
		t.Fatalf("expected the closed item and a new filed item, got %d", n)
	}
	if st = loadDocSyncState(docSyncFile()); st.NotWanted || st.Item == 0 {
		t.Fatalf("after the new filing the state must name the new item: %+v", st)
	}
}

func TestDocSyncItemResolution(t *testing.T) {
	open := ledger.Work{ID: 7, Title: "Write the missing core project documents", Stage: "ready"}
	closedNotWanted := ledger.Work{ID: 7, Title: "Write the missing core project documents", Stage: "archived"}
	delivered := ledger.Work{ID: 7, Title: "Write the missing core project documents", Stage: "live"}
	st := docSyncState{Item: 7}
	if !docSyncClosedAsNotWanted(st, []ledger.Work{closedNotWanted}, true) {
		t.Fatal("a closed item without delivery must record the opt-out")
	}
	if docSyncClosedAsNotWanted(st, []ledger.Work{delivered}, true) {
		t.Fatal("a delivered item must not record the opt-out")
	}
	if docSyncClosedAsNotWanted(st, []ledger.Work{closedNotWanted}, false) {
		t.Fatal("a closed item with nothing missing must not record the opt-out")
	}
	if docSyncClosedAsNotWanted(docSyncState{}, []ledger.Work{closedNotWanted}, true) {
		t.Fatal("no recorded item must not record the opt-out")
	}
	if docSyncClosedAsNotWanted(st, nil, true) {
		t.Fatal("a vanished item must not record the opt-out")
	}
	if got := docSyncOpenItem([]ledger.Work{open}, "Write the missing core project documents"); got != 7 {
		t.Fatalf("expected the open item, got %d", got)
	}
	if got := docSyncOpenItem([]ledger.Work{closedNotWanted}, "Write the missing core project documents"); got != 0 {
		t.Fatalf("a closed item is not open, got %d", got)
	}
	if got := docSyncOpenItem([]ledger.Work{open}, "Another title"); got != 0 {
		t.Fatalf("a different title is not the docs item, got %d", got)
	}
	if got := docSyncOpenItem(nil, "Write the missing core project documents"); got != 0 {
		t.Fatalf("an empty ledger has no open item, got %d", got)
	}
	// "released" is an active ledger stage: it waits for the live check, so
	// an item sitting at released is still unfinished and blocks a second
	// filing, and it records no opt-out.
	released := ledger.Work{ID: 7, Title: "Write the missing core project documents", Stage: "released"}
	if docSyncClosedAsNotWanted(st, []ledger.Work{released}, true) {
		t.Fatal("an item at released must not record the opt-out")
	}
	if got := docSyncOpenItem([]ledger.Work{released}, "Write the missing core project documents"); got != 7 {
		t.Fatalf("an item at released is still unfinished, got %d", got)
	}
	if got := docSyncOpenItem([]ledger.Work{delivered}, "Write the missing core project documents"); got != 0 {
		t.Fatalf("an item at live is delivered, got %d", got)
	}
}

// Only the Coordinator runs the core documents check: a `mw serve` start
// never files ledger work from it, while a real `mw loop` start on a bound
// project with all four documents plus the one-line CLAUDE.md files nothing
// and records the release and day beside the project file.
func TestDocSyncCoordinatorStart(t *testing.T) {
	db := pgtest.URL(t)
	ctx := context.Background()
	repo := docSyncBareRepo(t, map[string]string{
		"AGENTS.md":       "Read docs/product.md, docs/DESIGN.md and docs/SECURITY.md and keep them current.\n",
		"CLAUDE.md":       "Read AGENTS.md first.\n",
		"docs/product.md": "P\n", "docs/DESIGN.md": "D\n", "docs/SECURITY.md": "S\n",
	})
	path := docSyncBoundProject(t, ctx, db, repo, nil)
	bin := filepath.Join(t.TempDir(), "mw")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build mw: %v\n%s", err, out)
	}
	// The serve listener answers but files no ledger work and writes no
	// private docsync state.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	serve := exec.Command(bin, "serve", "-port", strconv.Itoa(port))
	serve.Env = []string{"PATH=" + os.Getenv("PATH"), "MW_DATABASE_URL=" + db, "MW_PROJECT=" + path, "MW_FLEET="}
	var buf strings.Builder
	serve.Stdout, serve.Stderr = &buf, &buf
	if err := serve.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { serve.Wait(); close(stopped) }()
	defer func() {
		serve.Process.Kill()
		<-stopped
	}()
	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	ok := false
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		select {
		case <-stopped:
			t.Fatalf("mw serve stopped: %s", buf.String())
		default:
		}
		if r, err := http.Get(url + "/api/version"); err == nil {
			r.Body.Close()
			if r.StatusCode == 200 {
				ok = true
				break
			}
		}
	}
	if !ok {
		t.Fatalf("mw serve did not answer: %s", buf.String())
	}
	// Give any misplaced serve-start check ample time to (wrongly) act.
	time.Sleep(2 * time.Second)
	if _, err := os.Stat(path + ".doctor/docsync.json"); err == nil {
		t.Fatalf("the serve listener ran the core documents check: %s", buf.String())
	}
	// The Coordinator start runs the check through the real binary.
	stateFile := filepath.Join(t.TempDir(), "docsync.json")
	loop := exec.Command(bin, "loop")
	loop.Env = []string{"PATH=" + os.Getenv("PATH"), "MW_DATABASE_URL=" + db, "MW_PROJECT=" + path,
		"MW_FLEET=", "MW_DOCS_SYNC_FILE=" + stateFile, "MW_LEADVIEW_INTERVAL=3600"}
	var lbuf strings.Builder
	loop.Stdout, loop.Stderr = &lbuf, &lbuf
	if err := loop.Start(); err != nil {
		t.Fatal(err)
	}
	loopStopped := make(chan struct{})
	go func() { loop.Wait(); close(loopStopped) }()
	defer func() {
		loop.Process.Kill()
		<-loopStopped
	}()
	var data []byte
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		select {
		case <-loopStopped:
			t.Fatalf("mw loop stopped: %s", lbuf.String())
		default:
		}
		if b, err := os.ReadFile(stateFile); err == nil {
			data = b
			break
		}
	}
	if data == nil {
		t.Fatalf("the Coordinator start did not run the core documents check: %s", lbuf.String())
	}
	t.Log("loop output:", lbuf.String())
	var st docSyncState
	if err := json.Unmarshal(data, &st); err != nil || st.Version == "" || st.Item != 0 || len(st.Missing) != 0 {
		t.Fatalf("Coordinator startup state %s (%v)", data, err)
	}
}

// extendDocs accepts only the reviewed Guidance change and swaps the policy
// transactionally, like the other extend commands.
func TestExtendDocsGuidancePolicy(t *testing.T) {
	db := pgtest.URL(t)
	ctx := t.Context()
	repo := docSyncBareRepo(t, map[string]string{
		"AGENTS.md":       "Read docs/product.md, docs/DESIGN.md and docs/SECURITY.md.\n",
		"docs/product.md": "P\n", "docs/DESIGN.md": "D\n", "docs/SECURITY.md": "S\n",
	})
	path := docSyncBoundProject(t, ctx, db, repo, nil)
	t.Setenv("MW_PROJECT", path)
	t.Setenv("MW_DATABASE_URL", db)
	p, _, err := runner.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ledger.Open(ctx, db, p.PolicyKey())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(t.TempDir(), "next.json")
	raw := map[string]any{}
	if b, err := os.ReadFile(path); err != nil || json.Unmarshal(b, &raw) != nil {
		t.Fatal(err, b)
	}
	raw["Guidance"] = []string{"AGENTS.md", "docs/product.md", "docs/DESIGN.md", "docs/SECURITY.md"}
	b, _ := json.Marshal(raw)
	if err = os.WriteFile(next, b, 0600); err != nil {
		t.Fatal(err)
	}
	if err = extendDocs([]string{next}); err != nil {
		t.Fatal(err)
	}
	// A project that changes anything else is refused before the swap.
	other := filepath.Join(t.TempDir(), "other.json")
	raw["Seconds"] = 601
	b, _ = json.Marshal(raw)
	if err = os.WriteFile(other, b, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MW_PROJECT", next)
	if err = extendDocs([]string{other}); err == nil {
		t.Fatal("a project that changes more than Guidance was accepted")
	}
}

// A long-running Coordinator re-checks main from inside its loop: after the
// first iteration the once-per-day gate blocks repeats on the same day, but
// when the day gate is older than 24 hours a later iteration fires the
// check again and rewrites the private state. A Coordinator that only
// checks once before entering the loop never rewrites it.
func TestDocSyncLoopRecheck(t *testing.T) {
	db := pgtest.URL(t)
	ctx := context.Background()
	repo := docSyncBareRepo(t, map[string]string{
		"AGENTS.md":       "Read docs/product.md, docs/DESIGN.md and docs/SECURITY.md and keep them current.\n",
		"CLAUDE.md":       "Read AGENTS.md first.\n",
		"docs/product.md": "P\n", "docs/DESIGN.md": "D\n", "docs/SECURITY.md": "S\n",
	})
	path := docSyncBoundProject(t, ctx, db, repo, nil)
	bin := filepath.Join(t.TempDir(), "mw")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build mw: %v\n%s", err, out)
	}
	stateFile := filepath.Join(t.TempDir(), "docsync.json")
	loop := exec.Command(bin, "loop")
	loop.Env = []string{"PATH=" + os.Getenv("PATH"), "MW_DATABASE_URL=" + db, "MW_PROJECT=" + path,
		"MW_FLEET=", "MW_DOCS_SYNC_FILE=" + stateFile, "MW_DOCS_SYNC_INTERVAL=200ms", "MW_LEADVIEW_INTERVAL=3600"}
	var lbuf strings.Builder
	loop.Stdout, loop.Stderr = &lbuf, &lbuf
	if err := loop.Start(); err != nil {
		t.Fatal(err)
	}
	loopStopped := make(chan struct{})
	go func() { loop.Wait(); close(loopStopped) }()
	defer func() {
		loop.Process.Kill()
		<-loopStopped
	}()
	// The first loop iteration runs the check and records today's day.
	var first docSyncState
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		select {
		case <-loopStopped:
			t.Fatalf("mw loop stopped: %s", lbuf.String())
		default:
		}
		if b, err := os.ReadFile(stateFile); err == nil && json.Unmarshal(b, &first) == nil && first.Day != "" {
			break
		}
	}
	if first.Day == "" {
		t.Fatalf("the first loop iteration did not run the check: %s", lbuf.String())
	}
	today := time.Now().UTC().Format(time.DateOnly)
	if first.Day != today {
		t.Fatalf("first check day %q, want %q", first.Day, today)
	}
	// Age the day gate past 24 hours and keep the same release: a later
	// loop iteration must fire the check again and rewrite the day.
	first.Day = "2000-01-01"
	if b, err := json.Marshal(first); err != nil || os.WriteFile(stateFile, b, 0o600) != nil {
		t.Fatal(err)
	}
	again := false
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		select {
		case <-loopStopped:
			t.Fatalf("mw loop stopped: %s", lbuf.String())
		default:
		}
		if b, err := os.ReadFile(stateFile); err == nil {
			var st docSyncState
			if json.Unmarshal(b, &st) == nil && st.Day == today {
				again = true
				break
			}
		}
	}
	if !again {
		t.Fatalf("the running Coordinator never re-checked main from a later loop iteration: %s", lbuf.String())
	}
	if strings.Count(lbuf.String(), "all four present") < 2 {
		t.Fatalf("expected the check to fire more than once: %s", lbuf.String())
	}
}

// docSyncLegacyIsolatedProject writes an approved legacy isolated project
// bound to the given bare repository, the exact dual-path migration policy
// plain Load rejects by design. Only LoadView, the way the running
// Coordinator loads it, accepts it.
func docSyncLegacyIsolatedProject(t *testing.T, repo string) string {
	t.Helper()
	root := t.TempDir()
	deps := filepath.Join(root, "deps")
	data := []byte("pinned\n")
	if err := os.WriteFile(deps, data, 0o600); err != nil {
		t.Fatal(err)
	}
	p := runner.Project{Repo: repo, Seconds: 600,
		Registry:         filepath.Join(root, "accounts"),
		ScenarioProducer: filepath.Join(root, "producer"),
		BuilderAccounts:  []string{"b"}, ReviewAccounts: []string{"r"},
		Builder: "exit 0", Review: "exit 0", Validate: "exit 0", Deploy: "exit 0", Live: "exit 0",
		TestRunner: `if [ "$PWD" = /work ]; then
  grep -qx pinned /dependencies
  echo historical-build
else
  echo full
fi`,
		MigrationChecks: map[string]string{"old": "exit 0", "unused": "exit 1"},
		MigrationSandbox: &runner.MigrationSandbox{Dependencies: deps,
			SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "project.json")
	if err = os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", p.PolicyKey())
	// Plain Load rejects such a project by design.
	if _, _, err := runner.Load(path); err == nil {
		t.Fatal("plain Load accepted an approved legacy isolated policy")
	}
	return path
}

// `mw docs` is a read-only status view and must work on an approved legacy
// isolated project, exactly the kind of installation whose Coordinator
// still runs the core documents check and files the item. Plain Load
// rejects such a project, so the view loads it with LoadView.
func TestDocSyncStatusApprovedLegacyIsolated(t *testing.T) {
	ctx := context.Background()
	repo := docSyncBareRepo(t, map[string]string{
		"AGENTS.md":       "Read docs/product.md, docs/DESIGN.md and docs/SECURITY.md and keep them current.\n",
		"CLAUDE.md":       "Read AGENTS.md first.\n",
		"docs/product.md": "P\n", "docs/DESIGN.md": "D\n", "docs/SECURITY.md": "S\n",
	})
	path := docSyncLegacyIsolatedProject(t, repo)
	t.Setenv("MW_PROJECT", path)
	t.Setenv("MW_DOCS_SYNC_FILE", filepath.Join(t.TempDir(), "docsync.json"))
	p, _, err := runner.LoadView(path)
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	errCh := make(chan error, 1)
	go func() { errCh <- docSyncStatus(ctx, p); w.Close() }()
	data, _ := io.ReadAll(r)
	r.Close()
	os.Stdout = stdout
	if err := <-errCh; err != nil {
		t.Fatalf("docSyncStatus on an approved legacy isolated project: %v", err)
	}
	status := string(data)
	for _, want := range []string{"AGENTS.md", "docs/product.md", "docs/DESIGN.md", "docs/SECURITY.md", "present,"} {
		if !strings.Contains(status, want) {
			t.Fatalf("status output %q lacks %q", status, want)
		}
	}
	if !strings.Contains(status, "not yet shared") {
		t.Fatalf("status output %q does not name the proposed Guidance change", status)
	}
	// The same view works through the real binary.
	bin := filepath.Join(t.TempDir(), "mw")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build mw: %v\n%s", err, out)
	}
	if out, err := exec.Command(bin, "docs").CombinedOutput(); err != nil {
		t.Fatalf("mw docs on an approved legacy isolated project: %v\n%s", err, out)
	} else if !strings.Contains(string(out), "docs/SECURITY.md") {
		t.Fatalf("mw docs output %q", out)
	}
}

// After the filed item delivers the documents and they land on main, the
// next daily or new-release check clears the recorded item, and `mw docs`
// no longer tells the operator to close an item or opt out when nothing is
// missing.
func TestDocSyncStateAfterDelivery(t *testing.T) {
	db := pgtest.URL(t)
	ctx := t.Context()
	p := docSyncFixture(t, db, map[string]string{"README.md": "# Deliv\n"}, nil)
	s := docSyncStore(t, ctx, db)
	out := docSyncRun(t, ctx, s, p)
	if !strings.Contains(out, "Filed work #") {
		t.Fatalf("first start output %q", out)
	}
	st := loadDocSyncState(docSyncFile())
	if st.Item == 0 || len(st.Missing) == 0 {
		t.Fatalf("state after filing %+v", st)
	}
	// The item is delivered: the documents land on main and the item
	// reaches the live stage in the real ledger.
	files := map[string]string{
		"AGENTS.md":       "Read docs/product.md, docs/DESIGN.md and docs/SECURITY.md and keep them current.\n",
		"CLAUDE.md":       "Read AGENTS.md first.\n",
		"docs/product.md": "P\n", "docs/DESIGN.md": "D\n", "docs/SECURITY.md": "S\n",
	}
	git := func(dir string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.invalid"}
		if o, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, o)
		}
	}
	workGit := filepath.Join(t.TempDir(), "seed")
	if err := os.MkdirAll(workGit, 0o700); err != nil {
		t.Fatal(err)
	}
	git(workGit, "clone", "-q", p.Repo, ".")
	for name, body := range files {
		path := filepath.Join(workGit, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(workGit, "add", ".")
	git(workGit, "commit", "-qm", "core docs")
	git(workGit, "push", "-q", "origin", "HEAD:refs/heads/main")
	conn, err := pgx.Connect(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{stage}','"live"') WHERE id=$1`, st.Item); err != nil {
		t.Fatal(err)
	}
	conn.Close(ctx)
	// The next day (and a new release) the check runs again and must clear
	// the delivered item instead of reporting it as still needed.
	st.Day, st.Version = "2000-01-01", "old-release"
	if err = saveDocSyncState(docSyncFile(), st); err != nil {
		t.Fatal(err)
	}
	out = docSyncRun(t, ctx, s, p)
	if !strings.Contains(out, "all four present") || strings.Contains(out, "Filed") {
		t.Fatalf("delivery check output %q", out)
	}
	if st = loadDocSyncState(docSyncFile()); st.Item != 0 || len(st.Missing) != 0 {
		t.Fatalf("delivered item not cleared: %+v", st)
	}
	// `mw docs` shows the delivered state and never suggests closing an
	// item or opting out while nothing is missing.
	stdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	errCh := make(chan error, 1)
	go func() { errCh <- docSyncStatus(ctx, p); w.Close() }()
	data, _ := io.ReadAll(r)
	r.Close()
	os.Stdout = stdout
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	status := string(data)
	for _, bad := range []string{"opt-out", "is filed for the missing", "is still open"} {
		if strings.Contains(status, bad) {
			t.Fatalf("status after delivery suggests stale work (%s): %q", bad, status)
		}
	}
	for _, want := range []string{"present,", "not yet shared"} {
		if !strings.Contains(status, want) {
			t.Fatalf("status after delivery %q lacks %q", status, want)
		}
	}
}
