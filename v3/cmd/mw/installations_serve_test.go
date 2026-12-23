package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// instRunEnv runs the real mw binary with extra operator environment such as
// MW_FEATURE_MAP or MW_CASE_ARCHIVE and fails on a nonzero exit.
func instRunEnv(t *testing.T, cli leadCLI, project string, extra []string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), cli.bin, args...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + cli.home, "MW_DATABASE_URL=" + cli.db}, extra...)
	if project != "" {
		cmd.Env = append(cmd.Env, "MW_PROJECT="+project)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("mw %s: %v\n%s\n%s", strings.Join(args, " "), err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

var instClient = http.Client{Timeout: 10 * time.Second}

func instGet(url string) (int, string) {
	r, err := instClient.Get(url)
	if err != nil {
		return 0, err.Error()
	}
	defer r.Body.Close()
	body, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(body)
}

// instServe starts mw serve for one project on a free loopback port with only
// the variables an operator sets for that installation. No launcher changes.
func instServe(t *testing.T, cli leadCLI, project string, env ...string) (string, func()) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	cmd := exec.Command(cli.bin, "serve", "-port", port)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + cli.home, "MW_DATABASE_URL=" + cli.db, "MW_PROJECT=" + project, "MW_FLEET="}, env...)
	out := &instBuf{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	stop := func() { cmd.Process.Kill(); <-exited }
	t.Cleanup(stop)
	url := "http://127.0.0.1:" + port
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		select {
		case <-exited:
			t.Fatalf("mw serve stopped: %s", out.String())
		default:
		}
		if code, _ := instGet(url + "/api/version"); code == 200 {
			return url, stop
		}
		if time.Now().After(deadline) {
			stop()
			t.Fatalf("mw serve did not answer: %s", out.String())
		}
	}
}

// instBlob reads one committed file from a bare repository, byte for byte.
func instBlob(t *testing.T, repo, rev, path string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", repo, "cat-file", "blob", rev+":"+path).Output()
	if err != nil {
		t.Fatalf("git cat-file %s:%s: %v", rev, path, err)
	}
	return string(out)
}

// instBuf collects the output of a running mw process.
type instBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *instBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *instBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

var instPassword = regexp.MustCompile(`temporary password (\S+)`)

// instOperator starts the private mw operator console for one project, as an
// operator would, and reads its temporary password from stderr.
func instOperator(t *testing.T, cli leadCLI, project string, env ...string) (string, string, func()) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	cmd := exec.Command(cli.bin, "operator", "-port", port)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + cli.home, "MW_DATABASE_URL=" + cli.db, "MW_PROJECT=" + project, "MW_FLEET="}, env...)
	out := &instBuf{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	stop := func() { cmd.Process.Kill(); <-exited }
	t.Cleanup(stop)
	url := "http://127.0.0.1:" + port
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		select {
		case <-exited:
			t.Fatalf("mw operator stopped: %s", out.String())
		default:
		}
		if m := instPassword.FindStringSubmatch(out.String()); m != nil {
			if code, _ := instAuth(url+"/api/version", m[1], ""); code == 200 {
				return url, m[1], stop
			}
		}
		if time.Now().After(deadline) {
			stop()
			t.Fatalf("mw operator did not answer: %s", out.String())
		}
	}
}

// instAuth sends a GET, or a JSON POST when body is set, to the operator console.
func instAuth(url, pass, body string) (int, string) {
	method, reader := "GET", io.Reader(nil)
	if body != "" {
		method, reader = "POST", strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		return 0, err.Error()
	}
	req.SetBasicAuth("operator", pass)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	r, err := instClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer r.Body.Close()
	data, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(data)
}

type instGuide struct {
	Revision, Blob, Text       string
	Editable, Withheld, Secret bool
}

func instReadGuide(t *testing.T, code int, body string) instGuide {
	t.Helper()
	var g instGuide
	if code != 200 || json.Unmarshal([]byte(body), &g) != nil {
		t.Fatalf("guide %d %s", code, body)
	}
	return g
}

// instGuideEdit changes AGENTS.md through Product → Project guide. In Chromium
// the shared mw serve page withholds the guide, and the private mw operator page
// previews it, edits a draft, previews the draft and submits it. The draft stays
// private, named by its digest, and the ordinary work item that the packaged mw
// guide-apply consumer builds passes the independent Code Reviewer and every
// delivery gate. It returns the item and the main revision with the merged guide.
func instGuideEdit(t *testing.T, cli leadCLI, f instFixture, root, shared string, env ...string) (int64, string) {
	t.Helper()
	base := f.head(t)
	oldText, newText := instAgents(f.name, "OLD"), instAgents(f.name, "NEW")
	oldMark, newMark := "OLD-"+f.name+"-marker", "NEW-"+f.name+"-marker"
	for _, line := range lmLines(t, filepath.Join(f.log, "markers")) {
		if !strings.HasSuffix(line, " "+oldMark) {
			t.Fatalf("a role read %q before the guide edit", line)
		}
	}
	op, pass, stop := instOperator(t, cli, f.project, append([]string{"MW_GUIDE_DRAFTS=" + f.drafts}, env...)...)
	defer stop()

	// Preview: the operator sees the committed guide, the shared dashboard withholds it.
	code, body := instAuth(op+"/api/guide", pass, "")
	view := instReadGuide(t, code, body)
	if view.Revision != base || view.Text != oldText || !view.Editable || view.Blob != lmGit(t, f.repo, "rev-parse", base+":AGENTS.md") {
		t.Fatalf("operator guide preview %s", body)
	}
	code, body = instGet(shared + "/api/guide")
	if s := instReadGuide(t, code, body); !s.Withheld || s.Text != "" || s.Editable || s.Revision != base || strings.Contains(body, oldMark) {
		t.Fatalf("shared guide preview %s", body)
	}

	// Submit through the real Product guide page in Chromium. Only when no
	// browser is available does the same request go to the operator API.
	var id int64
	if node := instNode(t, root); node != "" {
		id = instGuideBrowser(t, node, root, map[string]any{"shared": shared, "operator": op, "password": pass,
			"revision": view.Revision, "blob": view.Blob, "text": newText, "oldMarker": oldMark, "newMarker": newMark})
	} else {
		edit, err := json.Marshal(map[string]string{"base": view.Blob, "rev": view.Revision, "text": newText})
		if err != nil {
			t.Fatal(err)
		}
		code, body = instAuth(op+"/api/guide", pass, string(edit))
		var created struct {
			OK bool
			ID int64
		}
		if code != 200 || json.Unmarshal([]byte(body), &created) != nil || !created.OK || created.ID == 0 {
			t.Fatalf("guide proposal %d %s", code, body)
		}
		id = created.ID
	}
	sum := sha256.Sum256([]byte(newText))
	digest := hex.EncodeToString(sum[:])
	draft := filepath.Join(f.drafts, digest+".md")
	if info, err := os.Lstat(draft); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || lmRead(t, draft) != newText {
		t.Fatalf("private draft %s: %v", draft, err)
	}
	_, w := cli.work(t, f.project, id)
	if w.Title != instGuideTitle || !strings.Contains(w.Criteria, digest) || !strings.Contains(w.Criteria, "Base main "+base) ||
		!strings.Contains(w.Criteria, "AGENTS.md is blob "+view.Blob) || strings.Contains(w.Criteria, newMark) {
		t.Fatalf("guide work item %+v", w)
	}

	// Before merge the proposed text stays private to the operator.
	if state := cli.must(t, f.project, "", "state"); strings.Contains(state, newMark) {
		t.Fatal("mw state shows the draft text")
	}
	for _, path := range []string{"/api/state", "/api/guide", "/product", "/product/quality", "/product/guide"} {
		if code, body := instGet(shared + path); code != 200 || strings.Contains(body, newMark) {
			t.Fatalf("shared %s before merge: %d", path, code)
		}
	}
	if instBlob(t, f.repo, base, "AGENTS.md") != oldText || f.head(t) != base {
		t.Fatal("the proposal changed main before review")
	}

	// Delivery: the packaged consumer copies the draft, the independent Code
	// Reviewer compares the candidate bytes with it, and the item's own
	// Builder and review still read the approved OLD guide.
	roles := len(lmLines(t, filepath.Join(f.log, "roles")))
	marks := len(lmLines(t, filepath.Join(f.log, "markers")))
	cli.must(t, f.project, "", "run", strconv.FormatInt(id, 10))
	head := f.head(t)
	if _, w = cli.work(t, f.project, id); w.Stage != "live" || w.Candidate != head {
		t.Fatalf("guide work %+v main %s", w, head)
	}
	if lmGit(t, f.repo, "rev-parse", head+"^") != base || lmGit(t, f.repo, "diff", "--name-only", base, head) != "AGENTS.md" {
		t.Fatalf("main gained more than the guide edit: %s", head)
	}
	if merged := instBlob(t, f.repo, head, "AGENTS.md"); merged != newText || merged != lmRead(t, draft) {
		t.Fatalf("merged guide %q, proposed %q", merged, newText)
	}
	want := []string{"builder", "testrunner", "reviewer approved guide", "validator", "deployer", "live"}
	if got := lmLines(t, filepath.Join(f.log, "roles"))[roles:]; !slices.Equal(got, want) {
		t.Fatalf("guide roles %v, want %v", got, want)
	}
	old := base + " " + oldMark
	if got := lmLines(t, filepath.Join(f.log, "markers"))[marks:]; !slices.Equal(got, []string{"builder " + old, "reviewer " + old}) {
		t.Fatalf("guide edit roles read %v", got)
	}

	// After merge the operator preview shows the merged guide; sharing still needs review.
	code, body = instAuth(op+"/api/guide", pass, "")
	if g := instReadGuide(t, code, body); g.Revision != head || g.Text != newText {
		t.Fatalf("operator guide after merge %s", body)
	}
	code, body = instGet(shared + "/api/guide")
	if s := instReadGuide(t, code, body); !s.Withheld || s.Text != "" || s.Revision != head || strings.Contains(body, newMark) {
		t.Fatalf("shared guide after merge %s", body)
	}
	return id, head
}

var instSubmitted = regexp.MustCompile(`guide submitted as work #(\d+)`)

// instGuideBrowser drives /product/guide on the shared mw serve and the private
// mw operator in Chromium through tests/installations-guide.cjs and returns the
// work item the page reports.
func instGuideBrowser(t *testing.T, node, root string, guide map[string]any) int64 {
	t.Helper()
	data, err := json.Marshal(guide)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, filepath.Join(root, "tests", "installations-guide.cjs"))
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "MW_GUIDE="+string(data))
	out, err := cmd.CombinedOutput()
	m := instSubmitted.FindSubmatch(out)
	if err != nil || m == nil {
		t.Fatalf("browser guide edit: %v\n%s", err, out)
	}
	t.Logf("%s", out)
	id, err := strconv.ParseInt(string(m[1]), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// instNextRevision delivers the next goal after a guide edit and checks that
// the Lead, the Builder on both revisions, the Code Reviewer and interactive
// browser QA all read the merged guide from the approved main revision.
func instNextRevision(t *testing.T, cli leadCLI, f instFixture, goal, guided string) int64 {
	t.Helper()
	marks := len(lmLines(t, filepath.Join(f.log, "markers")))
	id := instDeliver(t, cli, f, goal)
	seen := guided + " NEW-" + f.name + "-marker"
	want := []string{"planner " + seen, "builder " + seen, "reviewer " + seen, "builder " + seen, "reviewer " + seen, "interactive " + seen}
	if got := lmLines(t, filepath.Join(f.log, "markers"))[marks:]; !slices.Equal(got, want) {
		t.Fatalf("next revision roles read %v, want %v", got, want)
	}
	return id
}

type instState struct {
	Paused bool
	Work   []struct {
		ID           int64
		Title, Stage string
	}
}

// instServed reads /api/state and maps each work ID to "title · stage".
func instServed(t *testing.T, url string) (instState, map[int64]string) {
	t.Helper()
	code, body := instGet(url + "/api/state")
	var st instState
	if code != 200 || json.Unmarshal([]byte(body), &st) != nil {
		t.Fatalf("served state %d %s", code, body)
	}
	work := map[int64]string{}
	for _, w := range st.Work {
		work[w.ID] = w.Title + " · " + w.Stage
	}
	return st, work
}

func instMap(t *testing.T, dir, repository string, features ...map[string]any) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"repository": repository, "featureMap": features})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fmt.Sprintf("map-%d.json", time.Now().UnixNano()))
	lmWrite(t, path, string(data), 0600)
	return path
}

func instFeature(name, flow, proof string, ids ...int64) map[string]any {
	return map[string]any{"name": name, "workIDs": ids, "flows": []map[string]any{{"name": flow, "steps": []string{"Open " + name},
		"expected": name + " shows current content", "proofs": []string{proof}}}}
}

type instFlow struct {
	Feature string `json:"feature"`
	Flow    string `json:"flow"`
	State   string `json:"state"`
}

type instSite struct {
	Name     string     `json:"name"`
	URL      string     `json:"url"`
	Work     int64      `json:"work"`
	Title    string     `json:"title"`
	Flows    []instFlow `json:"flows"`
	Counts   []string   `json:"counts"`
	Foreign  []string   `json:"foreign"`
	Hidden   []string   `json:"hidden"`
	Cases    []string   `json:"cases"`
	Imported bool       `json:"imported"`
}

// instDiscovery runs mw discover on the fresh installation, accepts the one
// pending proposal through the operator decision and verifies that the
// acceptance only added the proposed test links to MW_FEATURE_MAP.
func instDiscovery(t *testing.T, cli leadCLI, f instFixture, mapFile, flow string) {
	t.Helper()
	head := f.head(t)
	env := []string{"MW_FEATURE_MAP=" + mapFile}
	instRunEnv(t, cli, f.project, env, "discover", "run")
	if got := lmLines(t, filepath.Join(f.log, "discover")); len(got) != 1 || got[0] != head {
		t.Fatalf("discovery read %v, want %s", got, head)
	}
	var request struct{ Instruction string }
	if err := json.Unmarshal([]byte(lmRead(t, filepath.Join(f.log, "discover-request"))), &request); err != nil || request.Instruction == "" {
		t.Fatalf("discovery request %q %v", lmRead(t, filepath.Join(f.log, "discover-request")), err)
	}
	state := instProposals(t, mapFile+".proposals.json")
	if len(state.Proposals) != 1 || state.Proposals[0].Status != "pending" || state.Proposals[0].Verified {
		t.Fatalf("proposals %+v", state.Proposals)
	}
	if state.Revision != head {
		t.Fatalf("proposals computed at %q, main %s", state.Revision, head)
	}
	id := state.Proposals[0].ID
	show := instRunEnv(t, cli, f.project, env, "discover", "show")
	if !strings.Contains(show, `"`+id+`"`) || !strings.Contains(show, "pending") {
		t.Fatalf("discover show %s", show)
	}
	instRunEnv(t, cli, f.project, env, "discover", "accept", id)
	state = instProposals(t, mapFile+".proposals.json")
	if state.Proposals[0].Status != "accepted" {
		t.Fatalf("accepted proposal %+v", state.Proposals[0])
	}
	var m struct {
		FeatureMap []struct {
			Name  string `json:"name"`
			Flows []struct {
				Name       string            `json:"name"`
				Paths      []string          `json:"paths"`
				Discovered map[string]string `json:"discovered"`
			} `json:"flows"`
		} `json:"featureMap"`
	}
	if err := json.Unmarshal([]byte(lmRead(t, mapFile)), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.FeatureMap) != 1 || m.FeatureMap[0].Name != "Guide" || len(m.FeatureMap[0].Flows) != 1 {
		t.Fatalf("accepted map %+v", m.FeatureMap)
	}
	got := m.FeatureMap[0].Flows[0]
	// Accepting only added the proposed test links to the existing flow, with
	// the accepted proposal recorded with its Lead provenance.
	if got.Name != flow || !slices.Equal(got.Paths, []string{"GUIDE.md"}) || len(got.Discovered) != 0 {
		t.Fatalf("accepted flow %+v", got)
	}
	if state := instProposals(t, mapFile+".proposals.json"); state.Proposals[0].ID != id || state.Proposals[0].Status != "accepted" || state.Proposals[0].Verified {
		t.Fatalf("proposal provenance %+v", state.Proposals[0])
	}
}

func instProposals(t *testing.T, path string) (st struct {
	Revision  string
	Proposals []struct {
		ID, Status string
		Verified   bool
	}
}) {
	t.Helper()
	if err := json.Unmarshal([]byte(lmRead(t, path)), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// instSetupReports checks the packaged readiness and guidance reports of one
// installation: mw guidance lists the shared files and mw qa-setup accepts
// the interactive wrapper, its trigger paths and the private archive.
func instSetupReports(t *testing.T, cli leadCLI, f instFixture, head string) {
	t.Helper()
	var manifest struct {
		Revision string
		Included []struct{ Path string }
	}
	if err := json.Unmarshal([]byte(instRunEnv(t, cli, f.project, nil, "guidance")), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Revision != head || len(manifest.Included) != 2 ||
		manifest.Included[0].Path != "AGENTS.md" || manifest.Included[1].Path != "docs/product.md" {
		t.Fatalf("guidance manifest %+v", manifest)
	}
	report := instRunEnv(t, cli, f.project, nil, "qa-setup")
	for _, want := range []string{"Interactive QA", "GUIDE.md", "private directory", "[UX]", "Driver: configured."} {
		if !strings.Contains(report, want) {
			t.Fatalf("qa-setup report misses %q:\n%s", want, report)
		}
	}
	for _, missing := range []string{"is not an executable", "does not exist", "accessible to other users", "Add QAArchive", "add InteractiveQA"} {
		if strings.Contains(report, missing) {
			t.Fatalf("qa-setup report complains: %s", report)
		}
	}
}

// instAgentPool checks that mw agents reports each installation's pool: the
// Builder alias and the independent Code Reviewer alias, with registry health.
func instAgentPool(t *testing.T, cli leadCLI, f instFixture, builder, reviewer string) {
	t.Helper()
	var pool map[string]struct{ Roles []string }
	if err := json.Unmarshal([]byte(instRunEnv(t, cli, f.project, nil, "agents")), &pool); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pool[builder].Roles, []string{"Builder"}) || !slices.Equal(pool[reviewer].Roles, []string{"Code Reviewer"}) {
		t.Fatalf("agent pool %+v", pool)
	}
}

// instNode returns node when Playwright resolves from tests/. Without it the
// browser steps are skipped unless MW_REQUIRE_BROWSER_TESTS=1.
func instNode(t *testing.T, root string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err == nil {
		check := exec.Command(node, "-e", "require.resolve('playwright')")
		check.Dir = filepath.Join(root, "tests")
		err = check.Run()
	}
	if err != nil {
		if os.Getenv("MW_REQUIRE_BROWSER_TESTS") == "1" {
			t.Fatal("the browser checks need node with playwright:", err)
		}
		t.Log("skipping a browser check: node with playwright unavailable")
		return ""
	}
	return node
}

// instBrowser drives the real dashboards in Chromium through tests/installations.cjs.
func instBrowser(t *testing.T, root string, sites []instSite) {
	t.Helper()
	node := instNode(t, root)
	if node == "" {
		return
	}
	data, err := json.Marshal(sites)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, filepath.Join(root, "tests", "installations.cjs"))
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "MW_INSTALLATIONS="+string(data))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("browser check: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}
