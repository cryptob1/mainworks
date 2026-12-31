package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

// unwrapSandbox runs the exact wrapped check in its checkout instead of
// bubblewrap, so the offline rehearsal keeps the real 42, 79 and 75 mapping.
func unwrapSandbox(cmd *exec.Cmd) *exec.Cmd {
	dir := ""
	for i := 0; i+2 < len(cmd.Args); i++ {
		if cmd.Args[i] == "--ro-bind" && cmd.Args[i+2] == "/work" {
			dir = cmd.Args[i+1]
		}
	}
	sep := slices.Index(cmd.Args, "--")
	inner := exec.CommandContext(context.Background(), cmd.Args[sep+1], cmd.Args[sep+2:]...)
	inner.Dir, inner.Env, inner.Stdout, inner.Stderr = dir, cmd.Env, cmd.Stdout, cmd.Stderr
	return inner
}

func TestSandboxTransportHelper(t *testing.T) {
	if os.Getenv("MW_FAKE_SANDBOX") != "yes" {
		return
	}
	args := os.Args[len(os.Args)-6:]
	project, mode := args[1], args[5]
	h := snapshotHost{args[0], args[2], args[3], args[4], func() (*os.File, error) {
		if mode == "busy" {
			return nil, errors.New("snapshot slot busy")
		}
		// One admission slot per worker machine, shared by every project binding.
		lock, err := fileLock(args[4]+".admission.lock", syscall.LOCK_NB)
		if err != nil {
			return nil, fmt.Errorf("snapshot slot busy: %w", err)
		}
		return lock, nil
	}, func(cmd *exec.Cmd) (int, error) {
		err := job.Run(unwrapSandbox(cmd))
		if mode == "oom" {
			return -1, errors.New("snapshot check killed by 8 GiB memory limit (oom_kill=1)")
		}
		if err == nil {
			return 0, nil
		}
		var ex *exec.ExitError
		if errors.As(err, &ex) && ex.ExitCode() == 1 {
			return 1, nil
		}
		return -1, err
	}}
	var out bytes.Buffer
	if h.serveBound(context.Background(), os.Stdin, &out, project) != nil {
		os.Exit(75)
	}
	var reply sandboxReceipt
	if !snapshotDecode(out.Bytes(), &reply) {
		os.Exit(75)
	}
	switch mode {
	case "loss":
		os.Exit(1)
	case "wrong":
		reply.Request.Epoch++
	case "inventory":
		reply.Ran = reply.Ran[:len(reply.Ran)-1]
	case "attested-timeout":
		// The worker's own deadline receipt for the exact request.
		reply.Verdict = "timeout"
	}
	os.Stdout.Write(snapshotFrame(reply))
	os.Exit(0)
}

func TestRemoteSandboxPlacement(t *testing.T) {
	coordinator, first, second := strings.Repeat("b", 32), strings.Repeat("a", 32), strings.Repeat("c", 32)
	oldID := localMachineID
	localMachineID = func() string { return coordinator }
	t.Cleanup(func() { localMachineID = oldID })
	old := sandboxTransport
	t.Cleanup(func() { sandboxTransport = old })
	t.Setenv("PRIVATE_SENTINEL", "must not leak")
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, resumed := range []bool{false, true} {
		for _, mode := range []string{"pass", "fail", "infra", "oom", "refuse-then-pass", "busy", "tamper", "loss", "wrong", "inventory", "attested-timeout"} {
			name, checkContext := "fresh/"+mode, "candidate"
			if resumed {
				name, checkContext = "resumed/"+mode, "historical"
			}
			t.Run(name, func(t *testing.T) {
				p, _ := fixture(t)
				p.Seconds = 30
				config, scratch, ran := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "ran")
				clean := `test -z "${PRIVATE_SENTINEL-}${SSH_AUTH_SOCK-}${MW_DATABASE_URL-}"` + "\n"
				p.MigrationChecks = map[string]string{
					"test":       clean + `test -z "${MW_CHECK_CONTEXT-}"` + "\necho source-check-ran\necho source >> " + testShellQuote(ran) + "\n",
					"unselected": "exit 1\n",
				}
				p.TestRunner = clean + `test "$(git rev-parse HEAD)" = "$MW_REVISION"` + "\necho \"context=$MW_CHECK_CONTEXT\"\necho runner >> " + testShellQuote(ran) + "\n"
				switch mode {
				case "fail":
					p.TestRunner += "exit 1\n"
				case "infra":
					p.TestRunner += "exit 2\n"
				}
				deps := []byte("pinned\n")
				// The Coordinator never opens the bundle path: the worker's own pinned copy is verified.
				p.MigrationSandbox = &MigrationSandbox{Dependencies: "/absent/coordinator/bundle", SHA256: fmt.Sprintf("%x", sha256.Sum256(deps))}
				bundle := deps
				if mode == "tamper" {
					bundle = []byte("changed\n")
				}
				// One project's trusted binding, like /etc/mainworks/snapshot/sandbox/ohuck.
				dir := config
				must(t, os.MkdirAll(filepath.Join(dir, "checks"), 0700))
				for file, data := range map[string]string{"policy": p.policyKey(), "test-runner": p.TestRunner,
					"checks/test": p.MigrationChecks["test"], "dependencies": string(bundle)} {
					must(t, os.WriteFile(filepath.Join(dir, file), []byte(data), 0600))
				}
				calls, placed := 0, []string{}
				sandboxTransport = func(ctx context.Context, worker, project string) *exec.Cmd {
					if project != "ohuck" {
						t.Errorf("transport for project %q, want the bound ohuck", project)
					}
					calls++
					placed = append(placed, worker)
					m := mode
					if mode == "refuse-then-pass" {
						m = "pass"
						if worker == first {
							m = "busy"
						}
					}
					cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSandboxTransportHelper$", "--", worker, project, config, p.Repo, scratch, m)
					cmd.Env = []string{"MW_FAKE_SANDBOX=yes", "PATH=/usr/bin:/bin", "SSH_AUTH_SOCK=/tmp/agent.sock",
						"MW_DATABASE_URL=postgres://user:secret@db/mw", "PRIVATE_SENTINEL=leak"}
					return cmd
				}
				workers := first
				if mode == "refuse-then-pass" || mode == "busy" {
					workers += ", " + second
				}
				t.Setenv("MW_SANDBOX_WORKERS", workers)
				t.Setenv("MW_SANDBOX_PROJECT", "ohuck")
				head, err := p.Base(t.Context())
				must(t, err)
				a := ledger.Assignment{Work: ledger.Work{ID: 19, Epoch: 7, Stage: "verifying", Head: head}}
				if resumed {
					a.ResumedFrom, a.SourceChecks = "GY-1", []string{"test"}
				}
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				r := ledger.Result{Outcome: "retry"}
				err = p.execute(ctx, a, &r)
				got, _ := os.ReadFile(ran)
				marker := fmt.Sprintf("%s.mw-sandbox-%d", p.Repo, a.ID)
				_, markerErr := os.Stat(marker)
				pending := markerErr == nil
				want := "runner\n"
				if resumed {
					want = "source\nrunner\n"
				}
				switch mode {
				case "pass", "refuse-then-pass":
					if err != nil || string(got) != want || pending || !strings.Contains(r.Detail, "context="+checkContext) ||
						resumed != strings.Contains(r.Detail, "source-check-ran") {
						t.Fatalf("%v pending=%v ran=%q %s", err, pending, got, r.Detail)
					}
					if mode == "refuse-then-pass" && (calls != 2 || placed[1] != second || !strings.Contains(r.Detail, "snapshot slot busy")) {
						t.Fatalf("pre-admission refusal must select the next slot: %d %v %s", calls, placed, r.Detail)
					}
				case "fail":
					if err == nil || r.Outcome != "failed" || pending || string(got) != want {
						t.Fatalf("assertion must fail the check: %v %+v", err, r)
					}
				case "infra", "oom":
					if err == nil || r.Outcome != "retry" || pending || (mode == "oom" && !strings.Contains(r.Detail, "oom_kill=1")) {
						t.Fatalf("infrastructure must retry without a verdict: %v %+v", err, r)
					}
				case "busy", "tamper":
					if err == nil || r.Outcome != "slot" || pending || len(got) != 0 ||
						(mode == "busy" && calls != 2) || (mode == "tamper" && !strings.Contains(r.Detail, "SHA256 mismatch")) {
						t.Fatalf("refusal before launch must run nothing and hold: %v %d %q %+v", err, calls, got, r)
					}
				case "attested-timeout":
					if err == nil || r.Outcome != "retry" || pending || !strings.Contains(err.Error(), "attested") {
						t.Fatalf("a worker-attested deadline must retry without a verdict: %v pending=%v %+v", err, pending, r)
					}
				default:
					if err == nil || r.Outcome != "retry" || !pending || string(got) != want {
						t.Fatalf("lost or invalid receipt after launch must stay inconclusive: %v pending=%v %+v", err, pending, r)
					}
					again := ledger.Result{Outcome: "retry"}
					if err = p.execute(ctx, a, &again); err == nil || !strings.Contains(err.Error(), "blocked") || calls != 1 {
						t.Fatalf("duplicate dispatch: %v calls=%d", err, calls)
					}
				}
			})
		}
	}
}

func TestSandboxWorkersConfig(t *testing.T) {
	a, c := strings.Repeat("a", 32), strings.Repeat("c", 32)
	t.Setenv("MW_SANDBOX_WORKERS", " ")
	if got, err := sandboxWorkers(); err != nil || got != nil {
		t.Fatalf("blank must keep local placement: %v %v", got, err)
	}
	os.Unsetenv("MW_SANDBOX_WORKERS")
	if got, err := sandboxWorkers(); err != nil || got != nil {
		t.Fatalf("unset must keep local placement: %v %v", got, err)
	}
	t.Setenv("MW_SANDBOX_WORKERS", a+", "+c)
	if got, err := sandboxWorkers(); err != nil || !slices.Equal(got, []string{a, c}) {
		t.Fatalf("ordered slots: %v %v", got, err)
	}
	for _, bad := range []string{"gopro", a + "," + a, a + ",," + c, "-oProxyCommand=x", strings.ToUpper(a)} {
		t.Setenv("MW_SANDBOX_WORKERS", bad)
		if _, err := sandboxWorkers(); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	t.Setenv("MW_SANDBOX_PROJECT", "cortex")
	if got, err := sandboxProject(); err != nil || got != "cortex" {
		t.Fatalf("project binding: %q %v", got, err)
	}
	for _, bad := range []string{"", "Cortex", "../ohuck", "-ohuck", "oh/uck", strings.Repeat("a", 33)} {
		t.Setenv("MW_SANDBOX_PROJECT", bad)
		if _, err := sandboxProject(); err == nil {
			t.Fatalf("accepted project %q", bad)
		}
	}
}

func TestSandboxBoundaryAndRequest(t *testing.T) {
	args := sandboxArgs([]string{"--tmpfs", "/tmp"}, "/s", "/c", "true")
	joined := strings.Join(args, " ")
	for _, want := range []string{"--unshare-all", "--disable-userns", "--bind /s /scratch", "--ro-bind /c /work", "--remount-ro /"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("boundary lost %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "--setenv") || strings.Contains(joined, "--share-net") || args[len(args)-1] != "true" {
		t.Fatalf("unexpected boundary: %s", joined)
	}
	sha := strings.Repeat("1", 64)
	q := sandboxRequest{Kind: sandboxKind, Project: "ohuck", Nonce: strings.Repeat("n", 26), Policy: sha, Context: "candidate",
		Revision: strings.Repeat("3", 40), Base: strings.Repeat("4", 40), Worker: strings.Repeat("a", 32),
		Coordinator: strings.Repeat("b", 32), Checks: []sandboxCheck{{Name: "test", SHA256: sha}, {Name: sandboxRunner, SHA256: sha}},
		ID: 1, Epoch: 1, Deadline: time.Now().Add(time.Minute).UnixMilli()}
	if !q.valid() || !bytes.HasPrefix(snapshotFrame(q), sandboxPrefix) {
		t.Fatal("canonical request rejected")
	}
	for _, change := range []func(*sandboxRequest){
		func(q *sandboxRequest) { q.Checks = q.Checks[:1] },
		func(q *sandboxRequest) { q.Checks[0].Name = "../escape" },
		func(q *sandboxRequest) { q.Context = "fresh" },
		func(q *sandboxRequest) { q.Worker = q.Coordinator },
		func(q *sandboxRequest) { q.Dependencies = "not-a-digest" },
		func(q *sandboxRequest) { q.Project = "" },
		func(q *sandboxRequest) { q.Project = "../cortex" },
	} {
		bad := q
		bad.Checks = slices.Clone(q.Checks)
		change(&bad)
		if bad.valid() {
			t.Fatalf("accepted %+v", bad)
		}
	}
	reply := sandboxReceipt{Request: q, Verdict: "passed", Ran: []string{"test"}}
	if reply.consistent(q) {
		t.Fatal("partial inventory passed")
	}
	reply.Verdict, reply.Ran = "refused", []string{"test"}
	if reply.consistent(q) {
		t.Fatal("refusal after launch accepted")
	}
}

// sandboxBinding is one project's trusted binding on a fake worker: its own
// policy, commands, dependency bundle and mirror.
type sandboxBinding struct {
	p           Project
	config, ran string
}

func newSandboxBinding(t *testing.T, name string) *sandboxBinding {
	t.Helper()
	p, _ := fixture(t)
	p.Seconds = 30
	b := &sandboxBinding{config: t.TempDir(), ran: filepath.Join(t.TempDir(), "ran")}
	p.MigrationChecks = map[string]string{"test": "echo " + name + "-source\n"}
	p.TestRunner = "echo " + name + "-runner >> " + testShellQuote(b.ran) + "\n"
	deps := []byte(name + " pinned bundle\n")
	p.MigrationSandbox = &MigrationSandbox{Dependencies: "/absent/" + name + "/bundle", SHA256: fmt.Sprintf("%x", sha256.Sum256(deps))}
	b.p = p
	if err := os.MkdirAll(filepath.Join(b.config, "checks"), 0700); err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string]string{"policy": p.policyKey(), "test-runner": p.TestRunner,
		"checks/test": p.MigrationChecks["test"], "dependencies": string(deps)} {
		if err := os.WriteFile(filepath.Join(b.config, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

func TestRemoteSandboxTwoProjectsOneWorker(t *testing.T) {
	coordinator, worker := strings.Repeat("b", 32), strings.Repeat("a", 32)
	oldID := localMachineID
	localMachineID = func() string { return coordinator }
	t.Cleanup(func() { localMachineID = oldID })
	old := sandboxTransport
	t.Cleanup(func() { sandboxTransport = old })
	t.Setenv("MW_SANDBOX_WORKERS", worker)
	// One machine, like gopro: a shared scratch volume and admission slot and
	// a separate trusted binding per project.
	scratch := t.TempDir()
	bindings := map[string]*sandboxBinding{"ohuck": newSandboxBinding(t, "ohuck"), "cortex": newSandboxBinding(t, "cortex")}
	if bindings["ohuck"].p.Repo == bindings["cortex"].p.Repo || bindings["ohuck"].p.policyKey() == bindings["cortex"].p.policyKey() {
		t.Fatal("each project needs its own mirror and policy")
	}
	// route maps the SSH alias of a project to the binding its key reaches.
	route := map[string]string{"ohuck": "ohuck", "cortex": "cortex"}
	sandboxTransport = func(ctx context.Context, w, project string) *exec.Cmd {
		bound := route[project]
		b := bindings[bound]
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSandboxTransportHelper$", "--", w, bound, b.config, b.p.Repo, scratch, "pass")
		cmd.Env = []string{"MW_FAKE_SANDBOX=yes", "PATH=/usr/bin:/bin"}
		return cmd
	}
	verify := func(name string) (ledger.Result, error) {
		b := bindings[name]
		t.Setenv("MW_SANDBOX_PROJECT", name)
		head, err := b.p.Base(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		a := ledger.Assignment{Work: ledger.Work{ID: 23, Epoch: 3, Stage: "verifying", Head: head}}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		r := ledger.Result{Outcome: "retry"}
		err = b.p.execute(ctx, a, &r)
		if _, e := os.Stat(fmt.Sprintf("%s.mw-sandbox-%d", b.p.Repo, a.ID)); e == nil {
			t.Fatalf("%s left a pending marker: %v %s", name, err, r.Detail)
		}
		return r, err
	}
	ran := func(name string) string {
		got, _ := os.ReadFile(bindings[name].ran)
		return string(got)
	}
	for _, name := range []string{"ohuck", "cortex"} {
		if r, err := verify(name); err != nil || ran(name) != name+"-runner\n" {
			t.Fatalf("%s on its own binding: %v %q %s", name, err, ran(name), r.Detail)
		}
	}
	// Swapped aliases reach the other project's binding. The worker refuses
	// before reading its files or launching anything in either project.
	route["ohuck"], route["cortex"] = "cortex", "ohuck"
	for _, name := range []string{"ohuck", "cortex"} {
		if r, err := verify(name); err == nil || r.Outcome != "slot" || !strings.Contains(r.Detail, "another project") {
			t.Fatalf("cross-project request for %s must be refused before launch: %v %+v", name, err, r)
		}
	}
	for _, name := range []string{"ohuck", "cortex"} {
		if ran(name) != name+"-runner\n" {
			t.Fatalf("a cross-project request launched in %s: %q", name, ran(name))
		}
	}
	// Both bindings share the machine's one admission slot.
	route["ohuck"], route["cortex"] = "ohuck", "cortex"
	lock, err := fileLock(scratch+".admission.lock", syscall.LOCK_NB)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := verify("cortex"); err == nil || r.Outcome != "slot" || !strings.Contains(r.Detail, "snapshot slot busy") {
		t.Fatalf("a held slot must refuse the other project before launch: %v %+v", err, r)
	}
	lock.Close()
	if r, err := verify("cortex"); err != nil || ran("cortex") != "cortex-runner\ncortex-runner\n" {
		t.Fatalf("after the slot frees: %v %q %s", err, ran("cortex"), r.Detail)
	}
}

// serveSandboxFrame sends one request to a worker host bound to project and
// returns its receipt after the Coordinator's own receipt checks.
func serveSandboxFrame(t *testing.T, h snapshotHost, project string, q sandboxRequest) sandboxReceipt {
	t.Helper()
	read, write := io.Pipe()
	defer write.Close()
	go func() { _, _ = write.Write(snapshotFrame(q)) }()
	var out bytes.Buffer
	if err := h.serveBound(t.Context(), read, &out, project); err != nil {
		t.Fatal(err)
	}
	var reply sandboxReceipt
	if !snapshotDecode(out.Bytes(), &reply) || !bytes.Equal(snapshotFrame(reply.Request), snapshotFrame(q)) || !reply.consistent(q) {
		t.Fatalf("invalid receipt %q", out.String())
	}
	return reply
}

// workerSandboxFixture provisions one project binding for direct worker
// tests and returns the host and a canonical request for it.
func workerSandboxFixture(t *testing.T, run func(*exec.Cmd) (int, error)) (snapshotHost, sandboxRequest, string) {
	t.Helper()
	p, _ := fixture(t)
	head, err := p.Base(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	config, runner := t.TempDir(), "echo runner\n"
	for file, data := range map[string]string{"policy": p.policyKey(), "test-runner": runner} {
		if err := os.WriteFile(filepath.Join(config, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	worker := strings.Repeat("a", 32)
	h := snapshotHost{identity: worker, config: config, repo: p.Repo, scratch: t.TempDir(),
		admit: func() (*os.File, error) { return os.Open(os.DevNull) }, run: run}
	q := sandboxRequest{Kind: sandboxKind, Project: "ohuck", Nonce: strings.Repeat("n", 26), Policy: p.policyKey(),
		Context: "candidate", Revision: head, Base: head, Worker: worker, Coordinator: strings.Repeat("b", 32),
		Checks: []sandboxCheck{{Name: sandboxRunner, SHA256: snapshotDigest(runner)}}, ID: 1, Epoch: 1,
		Deadline: time.Now().Add(time.Minute).UnixMilli()}
	return h, q, p.Repo
}

func TestSandboxWorkerAttestedDeadline(t *testing.T) {
	var deadline time.Time
	launched := false
	h, q, _ := workerSandboxFixture(t, func(*exec.Cmd) (int, error) {
		launched = true
		// The check is still running when the worker's own deadline passes.
		time.Sleep(time.Until(deadline) + 300*time.Millisecond)
		return -1, errors.New("check stopped at the deadline")
	})
	deadline = time.Now().Add(3 * time.Second)
	q.Deadline = deadline.UnixMilli()
	reply := serveSandboxFrame(t, h, "ohuck", q)
	if reply.Verdict != "timeout" || !launched || !slices.Equal(reply.Ran, []string{sandboxRunner}) || time.Now().Before(deadline) {
		t.Fatalf("the worker must attest its own deadline without a verdict: %+v", reply)
	}
}

func TestSandboxWorkerRefusesBeforeLaunch(t *testing.T) {
	launched := false
	h, q, repo := workerSandboxFixture(t, func(*exec.Cmd) (int, error) {
		launched = true
		return 0, nil
	})
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"--git-dir=" + repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	// A commit with a separate history that the revision never descends from.
	unrelated := git("commit-tree", q.Revision+"^{tree}", "-m", "unrelated history")
	git("update-ref", "refs/heads/unrelated", unrelated)
	for _, c := range []struct{ name, bound, revision, base, want string }{
		{"non-ancestor base", "ohuck", q.Revision, unrelated, "missing sandbox history"},
		{"missing revision", "ohuck", strings.Repeat("d", len(q.Revision)), q.Revision, "refused before launch"},
		{"other project", "cortex", q.Revision, q.Revision, "another project"},
		{"unbound worker", "", q.Revision, q.Revision, "another project"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bad := q
			bad.Revision, bad.Base, bad.Deadline = c.revision, c.base, time.Now().Add(time.Minute).UnixMilli()
			reply := serveSandboxFrame(t, h, c.bound, bad)
			if reply.Verdict != "refused" || len(reply.Ran) != 0 || launched || !strings.Contains(string(reply.Log), c.want) {
				t.Fatalf("must refuse before launch: launched=%v %+v %s", launched, reply, reply.Log)
			}
		})
	}
	// A project-bound key accepts no preflight or post-merge request.
	var out bytes.Buffer
	if err := h.serveBound(t.Context(), strings.NewReader(`{"Nonce":"x"}`+"\n"), &out, "ohuck"); err == nil || out.Len() != 0 {
		t.Fatalf("a project-bound worker answered a snapshot frame: %v %q", err, out.String())
	}
}
