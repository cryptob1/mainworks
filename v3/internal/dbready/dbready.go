// Package dbready waits for a configured PostgreSQL database to accept
// connections. mw loop and mw serve probe the ledger database before they
// dispatch or serve, so a verified reboot that starts both systemd user
// services before the separate PostgreSQL container recovers through the
// supervisor's own retries instead of failing startup. The check probes
// immediately, proceeds promptly on success, retries only transient
// startup unavailability and never starts, stops or manages any database
// service. See docs/operations.md, Startup readiness.
package dbready

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultTimeout bounds one readiness wait when MW_DATABASE_READY_TIMEOUT
// is unset. Supervisor retries start a new bounded wait each time.
const DefaultTimeout = 90 * time.Second

// retryInterval is the fixed gap between probes after the immediate first
// probe. Short enough for a prompt start, sparse enough to leave a
// starting-up PostgreSQL alone.
const retryInterval = 500 * time.Millisecond

// Timeout reads MW_DATABASE_READY_TIMEOUT, the bounded wait for the
// readiness check. An invalid value is configuration, not unavailability.
func Timeout(env string, fallback time.Duration) (time.Duration, error) {
	if env == "" {
		return fallback, nil
	}
	seconds, err := time.ParseDuration(env)
	if err != nil || seconds <= 0 {
		return 0, fmt.Errorf("invalid MW_DATABASE_READY_TIMEOUT %q: use a positive duration such as 90s", env)
	}
	return seconds, nil
}

// Wait probes the database URL until it accepts a connection and answers
// a trivial read-only query, or until ctx passes its deadline or is
// canceled. It retries only transient startup unavailability: connection
// refusal while the server is not listening yet and PostgreSQL's own
// cannot-connect-now state while it is starting up. Authentication
// failure, invalid configuration and every other refusal fail at once
// with a clear message that names the SQLSTATE and never contains the
// connection string or its credentials.
//
// The URL is parsed the same way the ledger parses it, with
// pgxpool.ParseConfig, so the probe never rejects a private environment
// such as pool_max_conns that pgxpool consumes and a raw pgx.Config would
// send to the server as an unknown startup parameter.
func Wait(ctx context.Context, url string) error {
	if url == "" {
		return errors.New("set MW_DATABASE_URL: no database is configured for the readiness check")
	}
	poolCfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return errors.New("invalid database configuration: check MW_DATABASE_URL")
	}
	cfg := poolCfg.ConnConfig
	var last error
	for {
		err := probe(ctx, cfg, url)
		if err == nil {
			return nil
		}
		// A stop or deadline during a stalled probe reports the stop with
		// the probe's detail, not a bare transport error.
		if cause := ctx.Err(); cause != nil {
			if errors.Is(cause, context.Canceled) {
				return fmt.Errorf("readiness check canceled while waiting for the database: %v", redact(err, url))
			}
			return fmt.Errorf("database not ready before the readiness deadline: %v", redact(err, url))
		}
		if !transient(err) {
			return fmt.Errorf("database refused the readiness check: %v", redact(err, url))
		}
		last = err
		select {
		case <-ctx.Done():
			if cause := context.Cause(ctx); errors.Is(cause, context.Canceled) {
				return fmt.Errorf("readiness check canceled while waiting for the database: %v", redact(last, url))
			}
			return fmt.Errorf("database not ready before the readiness deadline: %v", redact(last, url))
		case <-time.After(retryInterval):
		}
	}
}

// probe opens one connection and runs a read-only query. It returns nil
// only when the server both accepted the connection and answered.
func probe(ctx context.Context, cfg *pgx.ConnConfig, url string) error {
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	err = conn.Ping(ctx)
	closeErr := conn.Close(ctx)
	if err != nil {
		return err
	}
	return closeErr
}

// transient reports whether the failure can clear on its own while
// PostgreSQL finishes starting. Everything else — wrong password, unknown
// database, bad URL, a server that rejected the protocol — is permanent
// configuration or setup and fails immediately.
func transient(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// 57P03 cannot_connect_now: "the database system is starting up".
		return pgErr.Code == "57P03"
	}
	// Dial failures surface as *net.OpError wrapping *os.SyscallError
	// wrapping the syscall.Errno. Refusal and a missing socket directory
	// clear when PostgreSQL starts listening.
	var syscallErr *os.SyscallError
	if errors.As(err, &syscallErr) {
		err = syscallErr.Err
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case syscall.ECONNREFUSED, syscall.ENOENT, syscall.ECONNRESET:
			return true
		}
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return netErr.Timeout()
	}
	return false
}

// redact removes the connection string and any embedded password from an
// error before it can reach a log. pgx errors do not carry the password,
// but the message must stay safe even when a future error echoes the DSN.
func redact(err error, url string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if url != "" {
		msg = strings.ReplaceAll(msg, url, "[redacted]")
	}
	if _, password, found := credentials(url); found && password != "" {
		// An empty password would replace the empty string everywhere and
		// shred the detail; there is nothing to hide in it anyway.
		msg = strings.ReplaceAll(msg, password, "[redacted]")
	}
	return errors.New(msg)
}

// credentials splits user:password@ from a connection URL. URLs only; the
// keyword form stores its password in a field pgx never echoes.
func credentials(url string) (user, password string, found bool) {
	at := strings.LastIndex(url, "@")
	if at < 0 {
		return "", "", false
	}
	rest := url[:at]
	slash := strings.LastIndex(rest, "/")
	if slash >= 0 {
		rest = rest[slash+1:]
	}
	colon := strings.Index(rest, ":")
	if colon < 0 {
		return rest, "", false
	}
	return rest[:colon], rest[colon+1:], true
}
