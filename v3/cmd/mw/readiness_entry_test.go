package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"mainworks.local/v3/internal/pgtest"
)

// Cold-start proofs for the two service entrypoints: mw loop and mw serve
// must wait for the configured PostgreSQL on a verified reboot where both
// systemd user services start before the separate database container
// accepts connections, and fail clearly on a readiness deadline without
// waiting forever. One-shot commands keep their immediate behavior.
// Run with MW_REQUIRE_DATABASE_TESTS=1 go test ./cmd/mw -run 'TestReady' -v

// readyProxy is a TCP proxy that stays refused until open() starts it, so
// the readiness check observes the real startup window of PostgreSQL.
type readyProxy struct {
	user   string
	addr   string
	target string // Unix socket directory of the disposable cluster
	l      net.Listener
}

func newReadyProxy(t *testing.T, dbURL string) *readyProxy {
	t.Helper()
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	user := u.User.Username()
	if user == "" {
		user = u.Query().Get("user")
	}
	if user == "" {
		user = "mw"
	}
	return &readyProxy{user: user, addr: addr, target: u.Query().Get("host")}
}

func (p *readyProxy) dsn() string {
	host, port, _ := net.SplitHostPort(p.addr)
	return fmt.Sprintf("postgres://%s@%s:%s/postgres?sslmode=disable", url.User(p.user), host, port)
}

// open starts forwarding connections to the disposable PostgreSQL socket,
// the moment the database container begins to accept connections.
func (p *readyProxy) open() error {
	l, err := net.Listen("tcp", p.addr)
	if err != nil {
		return err
	}
	p.l = l
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				target, err := net.Dial("unix", filepath.Join(p.target, ".s.PGSQL.5432"))
				if err != nil {
					return
				}
				defer target.Close()
				done := make(chan struct{}, 2)
				go func() { io.Copy(target, c); c.Close(); done <- struct{}{} }()
				go func() { io.Copy(c, target); target.Close(); done <- struct{}{} }()
				<-done
				<-done
			}()
		}
	}()
	return nil
}

func (p *readyProxy) close() {
	if p.l != nil {
		p.l.Close()
	}
}

func readyFixture(t *testing.T) (bin, project string, db *readyProxy) {
	t.Helper()
	url := pgtest.URL(t)
	dir := t.TempDir()
	goTool, err := exec.LookPath("go")
	if err != nil {
		goTool = filepath.Join(runtime.GOROOT(), "bin", "go")
	}
	bin = filepath.Join(dir, "mw")
	if out, err := exec.Command(goTool, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build mw: %v\n%s", err, out)
	}
	root := filepath.Join(dir, "pilot")
	if out, err := exec.Command("python3", "../../demo/setup.py", root).CombinedOutput(); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	return bin, filepath.Join(root, "project.json"), newReadyProxy(t, url)
}

// readyProcess is one started mw process with its exit channel and output.
type readyProcess struct {
	cmd   *exec.Cmd
	exits <-chan error
	dump  func() string
	halt  func()
}

// readyCmd starts mw with the delayed database and collects output.
func readyCmd(t *testing.T, bin string, env []string, args ...string) *readyProcess {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "MW_FLEET="}, env...)
	out := &instBuf{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exits := make(chan error, 1)
	go func() { exits <- cmd.Wait() }()
	r := &readyProcess{
		cmd:   cmd,
		exits: exits,
		dump:  out.String,
		halt: func() {
			cmd.Process.Kill()
			select {
			case <-exits:
			case <-time.After(10 * time.Second):
			}
		},
	}
	t.Cleanup(r.halt)
	return r
}

// exited reports a completed run inside the window, or nil while running.
func (r *readyProcess) exited(within time.Duration) error {
	select {
	case err := <-r.exits:
		return err
	case <-time.After(within):
		return nil
	}
}

func (r *readyProcess) term() error {
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	select {
	case err := <-r.exits:
		return err
	case <-time.After(30 * time.Second):
		return fmt.Errorf("SIGTERM did not stop mw within 30s")
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

// mw loop survives the refused startup window, then proceeds to dispatch
// once PostgreSQL accepts connections, and still stops on SIGTERM.
func TestReadyLoopDelayedDatabase(t *testing.T) {
	bin, project, db := readyFixture(t)
	defer db.close()
	r := readyCmd(t, bin, []string{"MW_PROJECT=" + project, "MW_DATABASE_URL=" + db.dsn(), "MW_DATABASE_READY_TIMEOUT=60s"}, "loop")
	if err := r.exited(1500 * time.Millisecond); err != nil {
		t.Fatalf("mw loop exited during the startup window: %v\n%s", err, r.dump())
	}
	if out := r.dump(); strings.Contains(out, "readiness deadline") || strings.Contains(out, "postgres://") {
		t.Fatalf("loop logged readiness failures or the DSN: %s", out)
	}
	if err := db.open(); err != nil {
		t.Fatal(err)
	}
	if err := r.exited(3 * time.Second); err != nil {
		t.Fatalf("mw loop exited after the database became ready: %v\n%s", err, r.dump())
	}
	// SIGTERM still stops the loop gracefully.
	if err := r.term(); err != nil {
		t.Fatalf("mw loop ignored SIGTERM after readiness: %v\n%s", err, r.dump())
	}
	if out := r.dump(); strings.Contains(out, "readiness deadline") || strings.Contains(out, "postgres://") {
		t.Fatalf("loop logged readiness failures or the DSN: %s", out)
	}
}

// The bounded deadline stops mw loop with a clear failure inside the
// startup window, and the supervisor retry starts a fresh bounded wait.
func TestReadyLoopDeadlineExits(t *testing.T) {
	bin, project, db := readyFixture(t)
	r := readyCmd(t, bin, []string{"MW_PROJECT=" + project, "MW_DATABASE_URL=" + db.dsn(), "MW_DATABASE_READY_TIMEOUT=2s"}, "loop")
	start := time.Now()
	err := r.exited(60 * time.Second)
	if err == nil {
		r.halt()
		t.Fatalf("mw loop outlived its readiness deadline\n%s", r.dump())
	}
	if elapsed := time.Since(start); elapsed > 30*time.Second {
		t.Fatalf("readiness deadline took %s", elapsed)
	}
	out := r.dump()
	if !strings.Contains(out, "readiness deadline") {
		t.Fatalf("unclear deadline failure: %s", out)
	}
	if strings.Contains(out, "postgres://") {
		t.Fatalf("deadline failure leaked the DSN: %s", out)
	}
}

// A one-shot command keeps its immediate behavior: it never waits for the
// database and reports the refusal at once.
func TestReadyOneShotImmediate(t *testing.T) {
	bin, project, db := readyFixture(t)
	r := readyCmd(t, bin, []string{"MW_PROJECT=" + project, "MW_DATABASE_URL=" + db.dsn()}, "state")
	start := time.Now()
	err := r.exited(5 * time.Second)
	if err == nil {
		r.halt()
		t.Fatalf("one-shot state waited for the database\n%s", r.dump())
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("one-shot state waited %s for the database", elapsed)
	}
	if strings.Contains(r.dump(), "readiness deadline") {
		t.Fatalf("one-shot command used the readiness wait: %s", r.dump())
	}
}

// mw serve accepts requests only after PostgreSQL answers, then serves.
func TestReadyServeDelayedDatabase(t *testing.T) {
	bin, project, db := readyFixture(t)
	defer db.close()
	port := freePort(t)
	r := readyCmd(t, bin, []string{"MW_PROJECT=" + project, "MW_DATABASE_URL=" + db.dsn(), "MW_DATABASE_READY_TIMEOUT=60s"}, "serve", "-port", port)
	target := "http://127.0.0.1:" + port
	client := &http.Client{Timeout: 2 * time.Second}
	if resp, err := client.Get(target + "/api/version"); err == nil {
		resp.Body.Close()
		r.halt()
		t.Fatalf("mw serve answered before the database was ready\n%s", r.dump())
	}
	if err := db.open(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if err := r.exited(0); err != nil {
			t.Fatalf("mw serve exited during startup: %v\n%s", err, r.dump())
		}
		resp, err := client.Get(target + "/api/version")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			r.halt()
			t.Fatalf("mw serve did not answer after readiness: %s", r.dump())
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.halt()
	if out := r.dump(); strings.Contains(out, "postgres://") {
		t.Fatalf("serve logged the DSN: %s", out)
	}
}
