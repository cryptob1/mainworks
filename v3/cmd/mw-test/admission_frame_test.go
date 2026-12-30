package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/job"
)

// The trusted admission frame is reserved by the host supervisor before any
// candidate output and stripped by mw-test privately. A candidate can neither
// mint nor suppress it, and candidate bytes pass through verbatim.

func TestStartFrameStripsOnlyTheAdmissionFrame(t *testing.T) {
	var out bytes.Buffer
	var reports []job.TestProgress
	p := &job.TestProgress{}
	w := &startFrame{out: &out, p: p, report: func() { reports = append(reports, *p) }}

	// The supervisor's frame arrives first, alone in the first write.
	if n, err := w.Write([]byte{admissionStart}); err != nil || n != 1 {
		t.Fatalf("frame write: %d %v", n, err)
	}
	if !p.Started {
		t.Fatal("the frame must record Started")
	}
	if len(reports) != 1 {
		t.Fatal("the frame must be reported atomically")
	}
	// Candidate output passes verbatim, including its own leading control
	// bytes that only resemble the frame.
	payload := []byte{admissionStart, 0x02, 'h', 'i'}
	if n, err := w.Write(payload); err != nil || n != len(payload) {
		t.Fatalf("payload write: %d %v", n, err)
	}
	// A later stray frame byte is candidate data and must not be stripped.
	if n, err := w.Write([]byte{admissionStart}); err != nil || n != 1 {
		t.Fatalf("late frame write: %d %v", n, err)
	}
	if got := out.Bytes(); !bytes.Equal(got, []byte{admissionStart, 0x02, 'h', 'i', admissionStart}) {
		t.Fatalf("candidate output corrupted: %q", got)
	}

	// An adapter without the frame keeps its stdout untouched and stays
	// unadmitted.
	out.Reset()
	p2 := &job.TestProgress{}
	w2 := &startFrame{out: &out, p: p2, report: func() {}}
	if _, err := w2.Write([]byte("plain")); err != nil {
		t.Fatal(err)
	}
	if p2.Started || out.String() != "plain" {
		t.Fatalf("passthrough broken: %v %q", p2.Started, out.String())
	}
}

// The real placement path: fake Docker and SSH, real host supervisor. The
// supervisor reserves the first stdout byte after the verified container
// start; mw-test strips it and reports Started, and the candidate's own
// identical byte survives untouched.
func TestPlacementReportsTrustedStart(t *testing.T) {
	sha := checkout(t)
	progress := filepath.Join(os.Getenv("HOME"), "progress.json")
	t.Setenv(job.TestProgressEnv, progress)
	var out, log bytes.Buffer
	script := `printf '\003\003candidate output'`
	code := run([]string{"-image", pin, "-hosts", "local", "--", script}, sha, "", &out, &log, filepath.Join(os.Getenv("HOME"), "admission.lock"))
	if code != 0 {
		t.Fatalf("code %d: %s", code, log.String())
	}
	// Exactly mw-test's stripped frame is gone; both candidate bytes remain.
	// The supervisor's frame is gone; both candidate bytes survive.
	if got := out.Bytes(); string(got) != "\003\003candidate output" {
		t.Fatalf("candidate output not preserved verbatim: %q", got)
	}
	p, ok := job.ReadTestProgress(progress, 0, int64(1<<62))
	if !ok || !p.Started || p.Attempt == 0 || p.Busy {
		t.Fatalf("progress must attest a live admitted placement: %v %+v", ok, p)
	}
	if !strings.Contains(log.String(), "Running on local") {
		t.Fatal(log.String())
	}
}

// A placement that never starts keeps Started unset in the progress file:
// a Busy capacity wait can never carry a start attestation.
func TestPlacementWithoutStartStaysUnadmitted(t *testing.T) {
	sha := checkout(t)
	// Every slot appears held: the admission lock never engages, no
	// container runs, no frame is sent, and the wait ends in Busy.
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "flock"), []byte("#!/bin/sh\nexit 77\n"), 0700); err != nil {
		t.Fatal(err)
	}
	progress := filepath.Join(os.Getenv("HOME"), "progress.json")
	t.Setenv(job.TestProgressEnv, progress)
	var out, log bytes.Buffer
	code := run([]string{"-image", pin, "-timeout", "2s", "-hosts", "local", "--", "echo never"}, sha, "", &out, &log, filepath.Join(os.Getenv("HOME"), "admission.lock"))
	if code != slotBusy || out.Len() != 0 {
		t.Fatalf("code %d output %q: %s", code, out.String(), log.String())
	}
	p, ok := job.ReadTestProgress(progress, 0, int64(1<<62))
	if !ok || p.Started || !p.Busy || p.Attempt != 0 {
		t.Fatalf("capacity wait must stay unadmitted: %v %+v", ok, p)
	}
}
