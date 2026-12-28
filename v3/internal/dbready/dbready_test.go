package dbready

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"mainworks.local/v3/internal/pgtest"
)

// socketHost extracts the Unix socket directory from a pgtest URL so a TCP
// proxy can forward raw connections to the disposable PostgreSQL cluster.
func socketHost(t *testing.T, dbURL string) string {
	t.Helper()
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("host")
}

// refusedPort returns a loopback TCP address that currently refuses
// connections, the state of the PostgreSQL container before it listens.
func refusedPort(t *testing.T) (addr string, listen func()) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr = l.Addr().String()
	l.Close()
	listen = func() {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Errorf("proxy listener: %v", err)
			return
		}
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					target, err := net.Dial("unix", filepath.Join(proxySocket, ".s.PGSQL.5432"))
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
	}
	return addr, listen
}

var proxySocket string

func tcpURL(addr string) string {
	host, port, _ := net.SplitHostPort(addr)
	return fmt.Sprintf("postgres://mw@%s:%s/postgres?sslmode=disable", host, port)
}

// The check probes immediately when PostgreSQL already accepts
// connections and proceeds promptly: no fixed startup sleep.
func TestWaitAlreadyReady(t *testing.T) {
	dbURL := pgtest.URL(t)
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := Wait(ctx, dbURL); err != nil {
		t.Fatalf("ready database rejected: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("ready database took %s to pass", elapsed)
	}
}

// A refusal while the server does not listen yet is transient: the check
// retries until the database starts, then proceeds without any fixed
// sleep or unit ordering.
func TestWaitDelayedAvailability(t *testing.T) {
	dbURL := pgtest.URL(t)
	proxySocket = socketHost(t, dbURL)
	proxy, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	user := proxy.Query().Get("user")
	if user == "" {
		user = proxy.User.Username()
	}
	if user == "" {
		user = "mw"
	}
	addr, listen := refusedPort(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- Wait(ctx, strings.Replace(tcpURL(addr), "mw@", url.User(user).String()+"@", 1)) }()
	time.Sleep(300 * time.Millisecond)
	listen()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("delayed database rejected: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("delayed availability wait never returned")
	}
	if time.Since(start) > 30*time.Second {
		t.Fatal("wait exceeded its bound")
	}
}

// The readiness check accepts the pool parameters the ledger's pgxpool
// accepts: pgxpool consumes pool_max_conns itself, so the probe must not
// forward it to the server as an unknown startup parameter.
func TestWaitAcceptsPoolParameters(t *testing.T) {
	dbURL := pgtest.URL(t)
	withPool := dbURL + "&pool_max_conns=4&pool_min_conns=1"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := Wait(ctx, withPool); err != nil {
		t.Fatalf("pool parameters rejected: %v", err)
	}
}

// A deadline stops the bounded wait with a clear failure, and the message
// never contains the connection string or credentials.
func TestWaitDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	addr, listen := refusedPort(t)
	_ = listen
	secret := tcpURL(addr)
	secret = strings.Replace(secret, "mw@", "mw:not-the-real-password@", 1)
	start := time.Now()
	err := Wait(ctx, secret)
	if err == nil {
		t.Fatal("unreachable database passed the readiness check")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("deadline took %s", elapsed)
	}
	if !strings.Contains(err.Error(), "readiness deadline") {
		t.Fatalf("unclear deadline failure: %v", err)
	}
	if strings.Contains(err.Error(), "not-the-real-password") || strings.Contains(err.Error(), "postgres://") {
		t.Fatalf("readiness failure leaked credentials or the connection string: %v", err)
	}
}

// Cancelation stops the wait promptly; the supervisor can stop the service
// during the startup window.
func TestWaitCanceled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	addr, listen := refusedPort(t)
	_ = listen
	done := make(chan error, 1)
	go func() { done <- Wait(ctx, tcpURL(addr)) }()
	time.Sleep(300 * time.Millisecond)
	cancel()
	start := time.Now()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "canceled") {
			t.Fatalf("unclear cancelation: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancelation did not stop the wait")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("cancelation took %s", elapsed)
	}
}

// An unknown database is a permanent server refusal, not startup
// unavailability: the check fails at once with the SQLSTATE and no
// connection string.
func TestWaitPermanentServerRefusal(t *testing.T) {
	dbURL := pgtest.URL(t)
	target, parseErr := url.Parse(dbURL)
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	target.Path = "/no-such-database"
	u := target.String()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	start := time.Now()
	err := Wait(ctx, u)
	if err == nil {
		t.Fatal("unknown database passed the readiness check")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("permanent refusal retried for %s", elapsed)
	}
	if !strings.Contains(err.Error(), "3D000") || !strings.Contains(err.Error(), "refused the readiness check") {
		t.Fatalf("unclear permanent failure: %v", err)
	}
	if strings.Contains(err.Error(), "postgres://") {
		t.Fatalf("permanent failure leaked the connection string: %v", err)
	}
}

// An unparseable URL is invalid configuration and fails before any probe.
func TestWaitInvalidConfiguration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	start := time.Now()
	err := Wait(ctx, "postgres://mw:not-the-real-password@::bogus/db")
	if err == nil {
		t.Fatal("invalid configuration passed the readiness check")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("invalid configuration waited %s", elapsed)
	}
	if !strings.Contains(err.Error(), "invalid database configuration") {
		t.Fatalf("unclear configuration failure: %v", err)
	}
	if strings.Contains(err.Error(), "not-the-real-password") {
		t.Fatalf("configuration failure leaked credentials: %v", err)
	}
}

// A missing database URL is configuration, not unavailability.
func TestWaitMissingURL(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := Wait(ctx, "")
	if err == nil || !strings.Contains(err.Error(), "MW_DATABASE_URL") {
		t.Fatalf("missing URL unclear: %v", err)
	}
}

// Only transient startup unavailability retries. A PostgreSQL
// cannot-connect-now reply is the starting-up window; authentication
// failure and unknown databases are permanent.
func TestTransientClassification(t *testing.T) {
	startingUp := &pgconn.PgError{Code: "57P03", Message: "the database system is starting up"}
	if !transient(startingUp) {
		t.Fatal("cannot_connect_now must retry while PostgreSQL starts")
	}
	if transient(&pgconn.PgError{Code: "28P01", Message: "password authentication failed"}) {
		t.Fatal("authentication failure must fail at once")
	}
	if transient(&pgconn.PgError{Code: "3D000", Message: "database does not exist"}) {
		t.Fatal("unknown database must fail at once")
	}
	refused := fmt.Errorf("failed to connect: %w", fmt.Errorf("dial: %w", syscall.ECONNREFUSED))
	if !transient(refused) {
		t.Fatal("connection refusal must retry while the server is not listening yet")
	}
	socketMissing := fmt.Errorf("failed to connect: %w", syscall.ENOENT)
	if !transient(socketMissing) {
		t.Fatal("a socket directory that does not exist yet must retry")
	}
	if transient(errors.New("some other failure")) {
		t.Fatal("unknown failures must fail at once")
	}
}

// Every error path redacts the connection string and any embedded password.
func TestRedact(t *testing.T) {
	secret := "postgres://mw:secretpw@/postgres?host=/tmp/pg"
	err := redact(fmt.Errorf("failed to connect to %s: refused", secret), secret)
	if strings.Contains(err.Error(), "secretpw") || strings.Contains(err.Error(), "/tmp/pg") {
		t.Fatalf("redaction failed: %v", err)
	}
	if !strings.Contains(err.Error(), "refused") {
		t.Fatalf("redaction lost the failure detail: %v", err)
	}
	// An empty password must be skipped: replacing the empty string would
	// shred the message and hide the SQLSTATE.
	empty := "postgres://mw:@127.0.0.1:1/postgres"
	err = redact(errors.New("FATAL: password authentication failed (SQLSTATE 28P01)"), empty)
	if !strings.Contains(err.Error(), "SQLSTATE 28P01") || strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("empty password corrupted the detail: %v", err)
	}
	// A short password must not over-redact unrelated text.
	short := "postgres://mw:pg@127.0.0.1:1/postgres"
	err = redact(errors.New("dial pg: refused while reading page"), short)
	if !strings.Contains(err.Error(), "page") {
		t.Fatalf("short password over-redacted the detail: %v", err)
	}
}

// The configured deadline is bounded and validated as configuration.
func TestTimeoutParsing(t *testing.T) {
	t.Setenv("MW_DATABASE_READY_TIMEOUT", "500ms")
	if d, err := Timeout(os.Getenv("MW_DATABASE_READY_TIMEOUT"), DefaultTimeout); err != nil || d != 500*time.Millisecond {
		t.Fatalf("valid timeout rejected: %v %v", d, err)
	}
	t.Setenv("MW_DATABASE_READY_TIMEOUT", "-3s")
	if _, err := Timeout(os.Getenv("MW_DATABASE_READY_TIMEOUT"), DefaultTimeout); err == nil {
		t.Fatal("negative timeout accepted")
	}
	t.Setenv("MW_DATABASE_READY_TIMEOUT", "soon")
	if _, err := Timeout(os.Getenv("MW_DATABASE_READY_TIMEOUT"), DefaultTimeout); err == nil {
		t.Fatal("invalid timeout accepted")
	}
	if d, err := Timeout("", DefaultTimeout); err != nil || d != DefaultTimeout {
		t.Fatalf("default timeout rejected: %v %v", d, err)
	}
}
