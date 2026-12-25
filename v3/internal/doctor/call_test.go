package doctor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The doctor executable runs with no credentials: the caller's HOME and
// token variables are never forwarded into its environment, matching the
// documented protocol.
func TestCallDoesNotForwardHome(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "doctor")
	body := "#!/bin/sh\nenv | grep -E '^(HOME|GH_TOKEN|AWS_)=' > " + filepath.Join(dir, "env.txt") + "\nprintf '%s' '{\"code\":\"ok-set\",\"diagnosis\":\"d\",\"action\":\"none\"}'\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", "/home/operator-with-credentials")
	t.Setenv("GH_TOKEN", "test")
	if _, err := Call(context.Background(), script, Request{Task: 1, Stage: "verifying", Epoch: 1}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "env.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "HOME=") || strings.Contains(string(data), "GH_TOKEN=") || strings.Contains(string(data), "AWS_") {
		t.Fatal("credential environment leaked into the doctor process:", string(data))
	}
}

// Only the labels of the reserved approved account reach the doctor next
// to its identity; anything else the caller passes is dropped.
func TestCallWithForwardsOnlyAgentLabels(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "doctor")
	body := "#!/bin/sh\nenv > " + filepath.Join(dir, "env.txt") + "\nprintf '%s' '{\"code\":\"ok-set\",\"diagnosis\":\"d\",\"action\":\"none\"}'\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	agent := []string{"MW_ACCOUNT=lead", "MW_MODEL=small", "GH_TOKEN=test", "MW_HARNESS=bad\nvalue", "HOME=/root"}
	if _, err := CallWith(context.Background(), script, Request{Task: 4, Stage: "review", Epoch: 2, Incident: "d-1"}, agent); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "env.txt"))
	if err != nil {
		t.Fatal(err)
	}
	env := string(data)
	for _, want := range []string{"MW_ACCOUNT=lead\n", "MW_MODEL=small\n", "MW_DOCTOR_TASK=4\n", "MW_DOCTOR_INCIDENT=d-1\n"} {
		if !strings.Contains(env, want) {
			t.Fatal("the doctor lacks", want, env)
		}
	}
	for _, leak := range []string{"GH_TOKEN", "MW_HARNESS", "HOME="} {
		if strings.Contains(env, leak) {
			t.Fatal("the doctor received", leak, env)
		}
	}
}
