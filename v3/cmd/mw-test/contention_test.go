package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Disposable controlled locks and fake hosts only: real flock, Git archive,
// admission shell and exit translation, never a live host.
func TestSlotContention(t *testing.T) {
	for _, tc := range []struct {
		name, hosts, script string
		want, launches      int
	}{
		{"busy first and available second", "local,spare", `printf %s "$MW_REVISION"`, 0, 1},
		{"both busy then release", "local,spare", `printf %s "$MW_REVISION"`, 0, 1},
		{"cancelled before run", "local", "echo late", retry, 0},
		{"cancelled while waiting", "local", "echo late", retry, 0},
		{"expired deadline", "local", "echo late", retry, 0},
		{"deadline", "local", "echo late", slotBusy, 0},
		{"held until after deadline", "local", "echo late", slotBusy, 0},
		{"unavailable", "absent,io", "echo late", retry, 0},
		{"assertion", "local,spare", "exit 1", 1, 1},
		{"dropped after launch", "disconnect,spare", "echo once", retry, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sha := checkout(t)
			t.Setenv("MW_TEST_SLOTS", "1")
			dir := os.Getenv("HOME")
			concurrentDocker(t, dir)
			lock := filepath.Join(dir, "admission.lock")
			if err := os.Mkdir("spare", 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			timeout := "5s"
			switch tc.name {
			case "busy first and available second":
				held := flockPath(t, lock)
				defer held.Close()
			case "cancelled before run":
				cancel()
			case "expired deadline":
				var stop context.CancelFunc
				ctx, stop = context.WithDeadline(ctx, time.Now().Add(-time.Millisecond))
				defer stop()
			case "deadline":
				timeout = "1s"
				held := flockPath(t, lock)
				defer held.Close()
			case "held until after deadline":
				// Capacity returns 910 ms into a one-second budget, inside the
				// launch margin, so no new placement may start any more.
				timeout = "1s"
				held := flockPath(t, lock)
				defer held.Close()
				release := time.AfterFunc(910*time.Millisecond, func() { held.Close() })
				defer release.Stop()
			case "both busy then release", "cancelled while waiting":
				held := flockPath(t, lock)
				defer held.Close()
				release := flockPath(t, filepath.Join(dir, "spare", "admission.lock"))
				defer release.Close()
				progress := filepath.Join(dir, "progress")
				t.Setenv("MW_TEST_PROGRESS", progress)
				go func() {
					for ctx.Err() == nil {
						b, _ := os.ReadFile(progress)
						if bytes.Contains(b, []byte(`"Attempt":0`)) {
							if tc.name == "cancelled while waiting" {
								cancel()
							} else {
								release.Close()
							}
							return
						}
						time.Sleep(10 * time.Millisecond)
					}
				}()
			}
			var out, log bytes.Buffer
			start := time.Now()
			code := runContext(ctx, []string{"-image", pin, "-hosts", tc.hosts, "-timeout", timeout, "--", tc.script}, sha, "", &out, &log, lock)
			elapsed := time.Since(start)
			b, _ := os.ReadFile("invocations")
			if code != tc.want || bytes.Count(b, []byte("--entrypoint=/bin/sh")) != tc.launches {
				t.Fatalf("code %d, invocations %s, log %s", code, b, &log)
			}
			if tc.launches == 0 && strings.Contains(out.String(), "late") {
				t.Fatalf("launched without capacity or budget: %s %s", &out, &log)
			}
			switch tc.name {
			case "busy first and available second":
				if out.String() != sha || strings.Contains(log.String(), "Waiting for a free Test Runner slot") || !strings.Contains(log.String(), "Skip local") {
					t.Fatalf("ordered fallback failed: %s %s", &out, &log)
				}
			case "both busy then release":
				if out.String() != sha || !strings.Contains(log.String(), "Slot wait") || strings.Count(log.String(), "Skip local") < 2 {
					t.Fatalf("missing ordered recheck or revision: %s %s", &out, &log)
				}
			case "deadline", "held until after deadline":
				if elapsed > 1500*time.Millisecond || strings.Count(log.String(), "slot unavailable") > 4 {
					t.Fatalf("deadline or backoff lost after %s: %s", elapsed, &log)
				}
			case "cancelled while waiting":
				if elapsed > 2*time.Second || !strings.Contains(log.String(), "cancelled before launch") {
					t.Fatalf("cancellation did not interrupt backoff: %s", &log)
				}
			}
		})
	}
}
