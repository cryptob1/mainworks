package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"mainworks.local/v3/internal/job"
)

func TestHostTerminationEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, fixture, value, script, cause string
		code                                int
	}{
		{"contained timeout", "FIXTURE_CG", "", "flock child.lock sleep 20 & wait", job.ExecutionTimeout, 78},
		{"contained OOM overrides expiry", "FIXTURE_CG", "oom", "flock child.lock sleep 20 & wait", job.OutOfMemory, job.CgroupOOMExit},
		{"contained cancel", "FIXTURE_CG", "", "touch ../entered; flock child.lock sleep 20 & wait", "", 75},
		{"missing counter", "FIXTURE_CG", "missing", "exit 0", "", 75},
		{"shortage", "FIXTURE_MEMORY", "1", "exit 1", job.MemoryShortage, 75},
		{"oom overrides failure", "FIXTURE_OOM", "yes", "exit 1", job.OutOfMemory, 75},
		{"lost state", "FIXTURE_LOST", "yes", "echo timeout; exit 0", "", 75},
		{"hung", "FIXTURE_LOST", "", "flock child.lock sleep 20 & wait", job.ExecutionTimeout, 78},
		{"cancel", "FIXTURE_LOST", "", "touch ../entered; flock child.lock sleep 20 & wait", "", 75},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"-image", pin, "-timeout", "2s"}
			var sha string
			if tc.fixture == "FIXTURE_CG" {
				group := cgroupCheckout(t)
				sha = fakeSHA(t)
				args = append(args, "-cgroup-parent", group)
				defer func() {
					if entries, err := os.ReadDir(group); err != nil || len(entries) != 2 {
						t.Fatalf("group cleanup failed: %v %v", entries, err)
					}
				}()
			} else {
				sha = checkout(t)
			}
			cancelTest := tc.name == "cancel" || tc.name == "contained cancel"
			t.Setenv(tc.fixture, tc.value)
			path := filepath.Join(os.Getenv("HOME"), "progress")
			t.Setenv(job.TestProgressEnv, path)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if cancelTest {
				go func() {
					for ctx.Err() == nil {
						if _, err := os.Stat(filepath.Join(filepath.Dir(path), "entered")); err == nil {
							cancel()
							return
						}
						time.Sleep(10 * time.Millisecond)
					}
				}()
			}
			var out, log bytes.Buffer
			start := time.Now().UnixMilli()
			code := runContext(ctx, append(args, "--", tc.script), sha, "", &out, &log, path+".lock")
			p, ok := job.ReadTestProgress(path, start, time.Now().UnixMilli())
			if code != tc.code || p.Cause != tc.cause || tc.cause != "" && (!ok || p.Revision != sha) {
				t.Fatalf("code=%d progress=%+v log=%s", code, p, &log)
			}
			calls, _ := os.ReadFile("invocations")
			if tc.name == "shortage" {
				if bytes.Contains(calls, []byte("--entrypoint")) {
					t.Fatal("launched under memory pressure")
				}
			} else if !bytes.Contains(calls, []byte("rm --force")) {
				t.Fatal("missing forced cleanup")
			}
			if tc.name == "hung" || cancelTest || tc.cause == job.ExecutionTimeout || tc.code == job.CgroupOOMExit {
				if err := exec.Command("flock", "-w", "1", "work/child.lock", "true").Run(); err != nil {
					t.Fatal("surviving test descendant", err)
				}
			}
		})
	}
}
