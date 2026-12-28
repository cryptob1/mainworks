package runner

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"mainworks.local/v3/internal/diagnose"
	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

// launchCodeFile is the private file in the job directory where a trusted
// Builder or Code Reviewer adapter may record one fixed launch reason code
// before its first model request. The path never leaves the process.
const launchCodeFile = "launch-code"

func launchCodeEnv(home string) string {
	return "MW_LAUNCH_CODE=" + filepath.Join(home, launchCodeFile)
}

// launchCode returns the recorded code only when it is one of the exact
// accepted codes. The read is bounded, refuses links and anything but a
// regular file, and never classifies other content: unknown stays unknown.
func launchCode(home string) string {
	raw, err := job.ReadRegular(filepath.Join(home, launchCodeFile), diagnose.LaunchCodeLimit)
	if err != nil {
		return ""
	}
	if code := strings.TrimSpace(string(raw)); diagnose.ValidLaunchCode(code) {
		return code
	}
	return ""
}

// classifyLaunch records the launch code of a launched Builder or Code
// Reviewer attempt that is already a retry by its exit status, such as 75.
// Exit statuses keep their meaning: a rejection (exit 1) or a pass is never
// reclassified. Only the structured code counts, never the output, and the
// note names an alternate only on registry evidence.
func (p Project) classifyLaunch(a ledger.Assignment, home string, launched bool, r *ledger.Result) {
	if !launched || r.Outcome != "retry" || (a.Stage != "building" && a.Stage != "review") {
		return
	}
	code := launchCode(home)
	if code == "" {
		return
	}
	r.Launch = code
	r.Detail += "\n" + diagnose.LaunchSentence(code)
	// Positive evidence that this host lacks the runtime the alias launches:
	// hold new assignments for the alias until the probe publishes again.
	if code == diagnose.LaunchRuntimeMissing {
		p.holdRuntime(a.Account)
	}
	if alt, known := p.hasAlternate(a); known {
		r.LaunchNote = ledger.NoAlternateNote
		if alt {
			r.LaunchNote = ledger.AlternateNote
		}
	}
}

// runtimeHoldPath is the marker beside the shared registry that holds an
// alias whose launcher proved its configured runtime missing. Like the slot
// locks it applies to every project on this Coordinator, and it never leaves
// the process.
func (p Project) runtimeHoldPath(name string) string {
	return filepath.Join(filepath.Dir(p.Registry), "mw-"+name+".runtime-missing")
}

// holdRuntime records the registry version that still advertised the alias.
// In-flight work keeps its lease: only new reservations consult the hold.
func (p Project) holdRuntime(name string) {
	if p.Registry == "" || name == "" {
		return
	}
	info, err := os.Stat(p.Registry)
	if err != nil {
		return
	}
	f, err := os.OpenFile(p.runtimeHoldPath(name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(strconv.FormatInt(info.ModTime().UnixNano(), 10))
}

// runtimeHeld reports whether a hold for name is current: the registry is
// still the version published before the launch failed. Any fresh probe
// replaces the registry and ends the hold, so recovery needs no operator
// step. A corrupt marker is ignored, never treated as evidence.
func (p Project) runtimeHeld(name string) bool {
	if p.Registry == "" {
		return false
	}
	raw, err := job.ReadRegular(p.runtimeHoldPath(name), 32)
	if err != nil {
		return false
	}
	marked, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return false
	}
	info, err := os.Stat(p.Registry)
	return err != nil || info.ModTime().UnixNano() == marked
}
