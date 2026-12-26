package runner

import (
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/loopwatch"
)

func TestRunnerProgressHelpers(t *testing.T) {
	t.Run("nil loop supervisor stop", func(t *testing.T) {
		var s *loopSupervisor
		if got := s.Stop(); got != "" {
			t.Fatalf("Stop() = %q, want empty", got)
		}
	})

	t.Run("loop doctor prefers project setting", func(t *testing.T) {
		t.Setenv(loopwatch.DoctorEnv, "/opt/env-doctor")
		want := "/usr/local/bin/mw-doctor"
		p := Project{Doctor: want}
		if got := p.loopDoctor(); got != want {
			t.Fatalf("loopDoctor() = %q, want %q", got, want)
		}
	})

	t.Run("loop doctor falls back to absolute env", func(t *testing.T) {
		var p Project
		t.Setenv(loopwatch.DoctorEnv, "/opt/env-doctor")
		if got := p.loopDoctor(); got != "/opt/env-doctor" {
			t.Fatalf("loopDoctor() = %q, want env path", got)
		}
		t.Setenv(loopwatch.DoctorEnv, "relative/doctor")
		if got := p.loopDoctor(); got != "" {
			t.Fatalf("loopDoctor() = %q, want empty", got)
		}
	})

	t.Run("logBuffer preserves short progress output", func(t *testing.T) {
		var buf logBuffer
		msg := "=== RUN   TestExample\n--- PASS: TestExample (0.01s)\nPASS\n"
		if _, err := buf.WriteString(msg); err != nil {
			t.Fatalf("WriteString: %v", err)
		}
		if got := buf.String(); got != msg {
			t.Fatalf("String() = %q, want %q", got, msg)
		}
		if got := buf.Len(); got != len(msg) {
			t.Fatalf("Len() = %d, want %d", got, len(msg))
		}
		buf.Reset()
		if got := buf.String(); got != "" {
			t.Fatalf("after Reset(), String() = %q, want empty", got)
		}
	})

	t.Run("headTail bounds long output", func(t *testing.T) {
		long := strings.Repeat("progress line\n", 100)
		got := headTail(long, 128)
		if len(got) > 128 {
			t.Fatalf("len(headTail) = %d, want <= 128", len(got))
		}
		if !strings.Contains(got, "bytes omitted") {
			t.Fatalf("headTail missing omission marker: %q", got)
		}
	})

	t.Run("project lease and lane defaults", func(t *testing.T) {
		p := Project{Seconds: 60}
		if got := p.Lease(); got != 90*time.Second {
			t.Fatalf("Lease() = %v, want 90s", got)
		}
		if got := p.LaneLimit(); got != 2 {
			t.Fatalf("LaneLimit() = %d, want 2", got)
		}
		p.Rollback = "/usr/local/bin/rollback"
		p.TestLanes = 4
		if got := p.Lease(); got != 150*time.Second {
			t.Fatalf("Lease() with rollback = %v, want 150s", got)
		}
		if got := p.LaneLimit(); got != 4 {
			t.Fatalf("LaneLimit() = %d, want 4", got)
		}
	})
}
