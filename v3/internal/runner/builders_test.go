package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBuilderExtension(t *testing.T) {
	p, _ := fixture(t)
	dir := t.TempDir()
	write := func(name string, q Project) string {
		data, _ := json.Marshal(q)
		path := filepath.Join(dir, name+".json")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	host, _ := os.Hostname()
	codex := Account{Host: host, Roles: []string{"worker"}, State: "available", Slots: 1, ValidUntil: time.Now().Add(time.Hour),
		Agents: map[string]AgentSetup{"worker": {Harness: "codex", Model: "gpt-5"}}}
	gold := codex
	gold.Roles = []string{"reviewer"}
	spent := codex
	spent.State = "exhausted"
	expired := codex
	expired.ValidUntil = time.Now().Add(-time.Minute)
	elsewhere := codex
	elsewhere.Host = "elsewhere"
	reviewOnly := codex
	reviewOnly.Roles = []string{"reviewer"}
	p.BuilderAccounts = []string{"blue"}
	p.ReviewAccounts = []string{"gold"}
	p.Registry = filepath.Join(dir, "status.json")
	data, _ := json.Marshal(map[string]Account{"blue": codex, "gold": gold, "red": codex, "spent": spent,
		"expired": expired, "elsewhere": elsewhere, "reviewonly": reviewOnly})
	if err := os.WriteFile(p.Registry, data, 0600); err != nil {
		t.Fatal(err)
	}
	bound := write("bound", p)
	grown := p
	grown.BuilderAccounts = []string{"blue", "red"}
	path := write("grown", grown)
	_, oldKey, err := Load(bound)
	if err != nil {
		t.Fatal(err)
	}
	_, newKey, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	next, from, to, added, err := BuilderExtension(bound, path)
	if err != nil || from != oldKey || to != newKey || from == to || next.Repo != p.Repo || !slices.Equal(added, []string{"red"}) {
		t.Fatal(from, to, added, err)
	}
	for name, change := range map[string]func(*Project){
		"unchanged":       func(q *Project) {},
		"reordered":       func(q *Project) { q.BuilderAccounts = []string{"red", "blue"} },
		"replaced":        func(q *Project) { q.BuilderAccounts = []string{"red"} },
		"duplicate":       func(q *Project) { q.BuilderAccounts = []string{"blue", "blue"} },
		"repeated-new":    func(q *Project) { q.BuilderAccounts = []string{"blue", "red", "red"} },
		"reviewer-added":  func(q *Project) { q.BuilderAccounts = []string{"blue", "red"}; q.ReviewAccounts = []string{"gold", "red"} },
		"command-changed": func(q *Project) { q.Builder = "exit 0"; q.BuilderAccounts = []string{"blue", "red"} },
		"exhausted":       func(q *Project) { q.BuilderAccounts = []string{"blue", "spent"} },
		"expired":         func(q *Project) { q.BuilderAccounts = []string{"blue", "expired"} },
		"other-host":      func(q *Project) { q.BuilderAccounts = []string{"blue", "elsewhere"} },
		"no-worker-role":  func(q *Project) { q.BuilderAccounts = []string{"blue", "reviewonly"} },
		"missing-record":  func(q *Project) { q.BuilderAccounts = []string{"blue", "ghost"} },
	} {
		q := p
		change(&q)
		if _, _, _, _, err := BuilderExtension(bound, write(name, q)); err == nil {
			t.Fatal("accepted", name)
		}
	}
	empty := p
	empty.BuilderAccounts = nil
	if _, _, _, _, err := BuilderExtension(write("empty", empty), write("first", grown)); err == nil {
		t.Fatal("extended an empty builder pool")
	}
	// Without a registry no new account can be verified, so even a policy-only append is refused.
	static := p
	static.Registry = ""
	staticGrown := static
	staticGrown.BuilderAccounts = []string{"blue", "ghost"}
	if _, _, _, _, err := BuilderExtension(write("static", static), write("static-grown", staticGrown)); err == nil || !strings.Contains(err.Error(), "Registry") {
		t.Fatal("accepted an unverifiable static Builder", err)
	}
}
