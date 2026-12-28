package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"mainworks.local/v3/internal/dbready"
)

// readinessEnv is the bounded readiness deadline override, see
// docs/operations.md, Startup readiness.
const readinessEnv = "MW_DATABASE_READY_TIMEOUT"

// waitForDatabase probes the configured database before mw loop dispatches
// or mw serve and mw operator accept requests. On a cold reboot both
// systemd user services can start before the separate PostgreSQL container
// accepts connections: the probe waits for the transient startup window,
// the deadline stays bounded, and the supervisor's retries recover the
// service. One-shot commands such as mw state and mw step keep their
// immediate behavior and never wait.
func waitForDatabase(ctx context.Context, db string) error {
	// Like dispatch and step: stop the wait on SIGINT or SIGTERM so a
	// supervisor stop is not held hostage by the retry loop.
	readyCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	timeout, err := dbready.Timeout(os.Getenv(readinessEnv), dbready.DefaultTimeout)
	if err != nil {
		return err
	}
	readyCtx, cancel := context.WithTimeout(readyCtx, timeout)
	defer cancel()
	return dbready.Wait(readyCtx, db)
}
