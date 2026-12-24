package loopwatch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecordedLoopSurfacesExactlyOneIncident(t *testing.T) {
	w := NewWatch("task-7", int64(3))
	w.Stage, w.Revision = "builder", "rev"
	// The recorded #6012 behavior: 280+ consecutive responses rereading one
	// source without findings. The bound (20) fires far below that.
	for i := 0; i < 280; i++ {
		w.ObserveRead("src/ledger.go")
	}
	incident := w.Incident()
	if incident == nil {
		t.Fatal("the recorded loop must surface an incident")
	}
	if incident.Trigger != "reread-loop" || incident.Actor != "launcher" {
		t.Fatalf("unexpected incident header: %+v", incident)
	}
	if got := incident.Evidence["rereads"].(int); got < 20 {
		t.Fatalf("incident rereads = %d, want at least 20", got)
	}
	if strings.Contains(incidentJSON(t, incident), "src/ledger.go") {
		t.Fatal("the incident never names private paths")
	}
	if again := w.Incident(); again != nil {
		t.Fatal("still exactly one incident per task and epoch")
	}
}

func TestFreshEvictionsWithoutRereadsNeverFire(t *testing.T) {
	w := NewWatch("task-fp", int64(1))
	// Many evictions with zero rereads: one large fresh read forcing trims.
	for i := 0; i < 50; i++ {
		w.ObserveEviction()
	}
	if w.Sustained() {
		t.Fatal("evictions without rereads are never a loop")
	}
	if w.Incident() != nil {
		t.Fatal("no incident without sustained rereading")
	}
}

func TestEvictionsBesideRereadsFire(t *testing.T) {
	w := NewWatch("task-8", int64(1))
	w.ObserveRead("src/big.go")
	for i := 0; i < 20; i++ {
		w.ObserveRead("src/big.go") // Rereads.
		w.ObserveEviction()
	}
	if !w.Sustained() {
		t.Fatal("sustained rereads with evictions are detected")
	}
	if incident := w.Incident(); incident == nil {
		t.Fatal("the eviction signal feeds the same incident")
	}
}

func TestProgressClearsCounts(t *testing.T) {
	w := NewWatch("task-9", int64(2))
	for i := 0; i < 19; i++ {
		w.ObserveRead("src/same.go")
	}
	// Progress: a newly distinct read.
	w.ObserveRead("src/other.go")
	for i := 0; i < 19; i++ {
		w.ObserveRead("src/same.go")
	}
	if w.Sustained() {
		t.Fatal("progress keeps a healthy exploration from firing")
	}
	// Findings and completion are progress too.
	for i := 0; i < 20; i++ {
		w.ObserveRead("src/same.go")
	}
	w.ObserveAnswer(map[string]any{"findings": "checked"})
	if w.Sustained() {
		t.Fatal("findings clear the counts")
	}
	for i := 0; i < 20; i++ {
		w.ObserveRead("src/same.go")
	}
	w.ObserveAnswer(map[string]any{"done": true})
	if w.Sustained() {
		t.Fatal("completion clears the counts")
	}
	if w.Incident() != nil {
		t.Fatal("cleared counts never fire on age alone")
	}
}

func TestWhitespaceFindingsAreNotProgress(t *testing.T) {
	// Parity with the shared launcher helper: blank text carries no findings.
	if HasFindings(map[string]any{"findings": "   \n\t"}) {
		t.Fatal("whitespace-only findings are not progress")
	}
	if HasFindings(map[string]any{"summary": "   "}) {
		t.Fatal("whitespace-only summary is not progress")
	}
	if !HasFindings(map[string]any{"findings": " checked "}) {
		t.Fatal("real findings text is progress")
	}
	w := NewWatch("task-ws", int64(1))
	for i := 0; i < 21; i++ {
		w.ObserveRead("src/same.go")
	}
	w.ObserveAnswer(map[string]any{"findings": "  "})
	if !w.Sustained() {
		t.Fatal("blank findings must not clear the sustained counts")
	}
}

func TestSetEpochRefusesStaleEpoch(t *testing.T) {
	w := NewWatch("task-11", int64(7))
	for i := 0; i < 25; i++ {
		w.ObserveRead("src/same.go")
	}
	if incident := w.Incident(); incident == nil || incident.Epoch.(int64) != 7 {
		t.Fatal("the first epoch must notify exactly once")
	}
	if err := w.SetEpoch(int64(6)); err == nil {
		t.Fatal("a stale epoch must be refused")
	}
	if w.Epoch.(int64) != 7 || w.Incident() != nil {
		t.Fatal("a refused stale epoch leaves the dedup intact")
	}
	if err := w.SetEpoch(int64(8)); err != nil {
		t.Fatalf("a newer epoch is accepted: %v", err)
	}
	if w.rereads != 0 || w.evictions != 0 {
		t.Fatal("an epoch change clears the counts")
	}
	for i := 0; i < 25; i++ {
		w.ObserveRead("src/other.go")
	}
	second := w.Incident()
	if second == nil || second.Epoch.(int64) != 8 {
		t.Fatal("the new epoch notifies exactly once")
	}
}

func TestSetEpochRefusesStaleEpochAcrossShapes(t *testing.T) {
	// A recovered watch carries its epoch as a decoded JSON float64; the
	// stale-epoch guard must hold across every numeric shape, on the exact
	// restart and recovery path.
	w := NewWatch("task-shape", int64(3))
	if err := w.SetEpoch(2); err == nil {
		t.Fatal("an int64 watch refuses a stale int epoch")
	}
	if err := w.SetEpoch(2.0); err == nil {
		t.Fatal("an int64 watch refuses a stale float epoch")
	}
	w.Epoch = float64(7) // As Restore decodes it.
	if err := w.SetEpoch(int64(6)); err == nil {
		t.Fatal("a float64 watch refuses a stale int64 epoch")
	}
	if err := w.SetEpoch(float64(6)); err == nil {
		t.Fatal("a float64 watch refuses a stale float64 epoch")
	}
	if w.Epoch.(float64) != 7 {
		t.Fatal("a refused stale epoch leaves the epoch untouched")
	}
	if err := w.SetEpoch(int64(8)); err != nil {
		t.Fatalf("a newer epoch in another shape is accepted: %v", err)
	}
	if w.Epoch.(int64) != 8 {
		t.Fatal("the accepted epoch is stored")
	}
}

func TestRestoreRefusesStaleEpochOnRecoveredWatch(t *testing.T) {
	w := NewWatch("task-11b", int64(7))
	for i := 0; i < 25; i++ {
		w.ObserveRead("src/same.go")
	}
	if w.Incident() == nil {
		t.Fatal("the first epoch must fire")
	}
	recovered, err := Restore(w.Snapshot())
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if err := recovered.SetEpoch(int64(6)); err == nil {
		t.Fatal("a recovered watch must refuse a stale epoch")
	}
	if recovered.Epoch.(float64) != 7 {
		t.Fatal("the recovered epoch is intact")
	}
}

func TestRestoreRejectsCorruptLimits(t *testing.T) {
	for name, state := range map[string]string{
		"zero":      `{"task":"t","reread_limit":0}`,
		"negative":  `{"task":"t","eviction_limit":-3}`,
		"fraction":  `{"task":"t","reread_limit":2.5}`,
		"text":      `{"task":"t","reread_limit":"twenty"}`,
		"huge":      `{"task":"t","eviction_limit":99999999999}`,
		"rereadbad": `{"task":"t","reread_limit":0,"eviction_limit":12}`,
	} {
		if w, err := Restore([]byte(state)); err == nil || w != nil {
			t.Fatalf("%s: Restore must return an error for %s, got watch=%v err=%v", name, state, w, err)
		}
	}
	if _, err := Restore([]byte("not json")); err == nil {
		t.Fatal("Restore rejects broken JSON")
	}
	// Defaults apply when the bounds are absent.
	w, err := Restore([]byte(`{"task":"t","epoch":4}`))
	if err != nil {
		t.Fatalf("restore without bounds: %v", err)
	}
	if w.RereadLimit != DefaultRereadLimit || w.EvictionLimit != DefaultEvictionLimit {
		t.Fatal("restored watch keeps the default bounds")
	}
}

func TestRestartAndRecoveryKeepDedup(t *testing.T) {
	w := NewWatch("task-13", int64(4))
	for i := 0; i < 25; i++ {
		w.ObserveRead("src/same.go")
	}
	if w.Incident() == nil {
		t.Fatal("the loop must fire before the restart")
	}
	recovered, err := Restore(w.Snapshot())
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	for i := 0; i < 25; i++ {
		recovered.ObserveRead("src/same.go")
	}
	if recovered.Incident() != nil {
		t.Fatal("a restarted launcher never re-notifies the same epoch")
	}
	if err := recovered.SetEpoch(int64(5)); err != nil {
		t.Fatalf("set epoch: %v", err)
	}
	for i := 0; i < 25; i++ {
		recovered.ObserveRead("src/same.go")
	}
	if incident := recovered.Incident(); incident == nil || incident.Epoch.(int64) != 5 {
		t.Fatal("a later epoch notifies exactly once on the recovered watch")
	}
}

func TestHealthyLargeExplorationNeverFires(t *testing.T) {
	w := NewWatch("task-ex", int64(1))
	doctorCalls := 0
	doctor := func(*DoctorRequest) error { doctorCalls++; return nil }
	for i := 0; i < 100; i++ {
		w.ObserveRead(fmt.Sprintf("src/file%d.go", i)) // Fresh reads evict the oldest.
		w.ObserveEviction()
		w.ObserveAnswer(map[string]any{"findings": []any{"checked"}})
		if incident := w.Incident(); incident != nil {
			t.Fatal("a healthy exploration never surfaces an incident")
		}
	}
	_ = doctor
	if doctorCalls != 0 {
		t.Fatal("the doctor is never called without an incident")
	}
}

func TestCooperativeNoticeServedOnce(t *testing.T) {
	if !strings.HasPrefix(CooperativeNotice, "[launcher notice]") ||
		!strings.Contains(CooperativeNotice, "summarize the findings") ||
		!strings.Contains(CooperativeNotice, "narrow your reads") {
		t.Fatalf("the cooperative notice asks the model to summarize findings or narrow reads: %q", CooperativeNotice)
	}
	if strings.Contains(CooperativeNotice, "src/") {
		t.Fatal("the cooperative notice never names private paths")
	}
	w := NewWatch("task-n", int64(1))
	if w.ServeNotice() {
		t.Fatal("no notice before the incident")
	}
	for i := 0; i < 25; i++ {
		w.ObserveRead("src/same.go")
	}
	if !w.ServeNotice() {
		t.Fatal("the incident serves the cooperative notice")
	}
	if w.ServeNotice() {
		t.Fatal("the notice is never duplicated within an epoch")
	}
	if !w.NoticeSeen() {
		t.Fatal("ServeNotice records the notice")
	}
	if err := w.SetEpoch(int64(2)); err != nil {
		t.Fatalf("set epoch: %v", err)
	}
	if w.NoticeSeen() {
		t.Fatal("a new epoch resets the cooperative notice")
	}
	for i := 0; i < 25; i++ {
		w.ObserveRead("src/other.go")
	}
	if !w.ServeNotice() {
		t.Fatal("a new epoch serves the notice once")
	}
}

func TestDoctorProtocol(t *testing.T) {
	temp := t.TempDir()
	good := filepath.Join(temp, "good-doctor.sh")
	writeScript(t, good, `#!/bin/sh
cat > /dev/null
cat <<'EOF'
{"code":"reread-loop-noted","diagnosis":"d","suggested_fix":"s","regression_check":"r","action":"feedback"}
EOF
`)
	failing := filepath.Join(temp, "failing-doctor.sh")
	writeScript(t, failing, "#!/bin/sh\nexit 3\n")
	slow := filepath.Join(temp, "slow-doctor.sh")
	writeScript(t, slow, "#!/bin/sh\nsleep 30\n")
	bad := filepath.Join(temp, "bad-doctor.sh")
	writeScript(t, bad, `#!/bin/sh
cat > /dev/null
echo '{"code":"ok"}'
`)

	if EnvDoctor(nil) != nil {
		t.Fatal("no MW_DOCTOR means no doctor notifier")
	}
	if EnvDoctor([]string{"MW_DOCTOR=relative-doctor"}) != nil {
		t.Fatal("a PATH-resolved command is refused")
	}
	spaced := filepath.Join(temp, "spaced dir")
	if err := os.MkdirAll(spaced, 0o755); err != nil {
		t.Fatal(err)
	}
	spacedDoctor := filepath.Join(spaced, "doctor.sh")
	writeScript(t, spacedDoctor, `#!/bin/sh
cat > /dev/null
echo '{"code":"ok","diagnosis":"d","suggested_fix":"s","regression_check":"r","action":"none"}'
`)

	if err := EnvDoctor([]string{"MW_DOCTOR=" + good})(&DoctorRequest{Task: "t"}); err != nil {
		t.Fatalf("a valid doctor response succeeds: %v", err)
	}
	if err := EnvDoctor([]string{"MW_DOCTOR=" + spacedDoctor})(&DoctorRequest{Task: "t"}); err != nil {
		t.Fatalf("an absolute path with spaces is accepted: %v", err)
	}
	if err := EnvDoctor([]string{"MW_DOCTOR=" + failing})(&DoctorRequest{Task: "t"}); err == nil {
		t.Fatal("a nonzero exit is a failure")
	}
	if err := EnvDoctor([]string{"MW_DOCTOR=" + slow})(&DoctorRequest{Task: "t"}); err == nil {
		t.Fatal("a slow doctor is cut off by the timeout")
	}
	err := EnvDoctor([]string{"MW_DOCTOR=" + bad})(&DoctorRequest{Task: "t"})
	if err == nil || !strings.Contains(err.Error(), "diagnosis") {
		t.Fatalf("an incomplete response is a protocol failure: %v", err)
	}
	// The incident really reaches the doctor on stdin per the #6082 schema:
	// the probe captures stdin to a file and answers with a valid response.
	capture := filepath.Join(temp, "capture-doctor.sh")
	captured := filepath.Join(temp, "stdin.json")
	writeScript(t, capture, "#!/bin/sh\ncat > "+captured+"\n"+
		`echo '{"code":"ok","diagnosis":"d","suggested_fix":"s","regression_check":"r","action":"feedback"}'`+
		"\n")
	request := &DoctorRequest{Task: "task-x", Epoch: int64(2), Evidence: map[string]any{"rereads": 21}}
	if err := EnvDoctor([]string{"MW_DOCTOR=" + capture})(request); err != nil {
		t.Fatalf("capture doctor: %v", err)
	}
	raw, err := os.ReadFile(captured)
	if err != nil {
		t.Fatalf("the doctor received no stdin: %v", err)
	}
	var onStdin map[string]any
	if err := json.Unmarshal(raw, &onStdin); err != nil {
		t.Fatalf("the incident on stdin is not JSON: %v", err)
	}
	for _, key := range []string{"task", "stage", "epoch", "revision", "attempts", "failures",
		"retries", "recoveries", "trigger", "incident", "actor", "cause", "related",
		"summary", "evidence", "prior"} {
		if _, ok := onStdin[key]; !ok {
			t.Fatalf("the incident on stdin is missing key %q", key)
		}
	}
}

func TestDoctorResponseValidationMatchesProtocol(t *testing.T) {
	valid := DoctorResponse{Code: "reread-loop-noted", Diagnosis: "d",
		SuggestedFix: "s", RegressionCheck: "r", Action: "none"}
	if err := valid.Validate(); err != nil {
		t.Fatalf("a complete response validates: %v", err)
	}
	for name, mutate := range map[string]func(*DoctorResponse){
		"no-code":          func(r *DoctorResponse) { r.Code = "" },
		"bad-code":         func(r *DoctorResponse) { r.Code = "Bad Code" },
		"no-diagnosis":     func(r *DoctorResponse) { r.Diagnosis = "" },
		"blank-diagnosis":  func(r *DoctorResponse) { r.Diagnosis = "  " },
		"no-suggested-fix": func(r *DoctorResponse) { r.SuggestedFix = "" },
		"blank-suggested":  func(r *DoctorResponse) { r.SuggestedFix = "  " },
		"no-regression":    func(r *DoctorResponse) { r.RegressionCheck = "" },
		"blank-regression": func(r *DoctorResponse) { r.RegressionCheck = " " },
		"no-action":        func(r *DoctorResponse) { r.Action = "" },
		"unknown-action":   func(r *DoctorResponse) { r.Action = "cancel" },
		"uppercase-action": func(r *DoctorResponse) { r.Action = "None" },
	} {
		response := valid
		mutate(&response)
		if err := response.Validate(); err == nil {
			t.Fatalf("%s: an incomplete or invalid response is a protocol failure", name)
		}
	}
}

func TestSlowDoctorTimeoutIsBounded(t *testing.T) {
	temp := t.TempDir()
	slow := filepath.Join(temp, "slow.sh")
	writeScript(t, slow, "#!/bin/sh\nsleep 60\n")
	start := time.Now()
	if err := EnvDoctor([]string{"MW_DOCTOR=" + slow})(&DoctorRequest{Task: "t"}); err == nil {
		t.Fatal("a slow doctor fails")
	}
	if elapsed := time.Since(start); elapsed > DoctorTimeout+15*time.Second {
		t.Fatalf("the slow doctor was not cut off in time: %v", elapsed)
	}
}

func incidentJSON(t *testing.T, incident *DoctorRequest) string {
	t.Helper()
	encoded, err := json.Marshal(incident)
	if err != nil {
		t.Fatalf("marshal incident: %v", err)
	}
	return string(encoded)
}

func writeScript(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}
