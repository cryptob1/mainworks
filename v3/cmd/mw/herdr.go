package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"mainworks.local/v3/internal/job"
)

type herdrBinding struct {
	Pane      string `json:"pane_id"`
	Workspace string `json:"workspace_id"`
	Terminal  string `json:"terminal_id"`
	Agent     string `json:"agent"`
}

type herdrPane struct {
	herdrBinding
	Name   string `json:"name"`
	Prompt bool   `json:"prompt"`
	handle string
}

type herdrConfig struct {
	Repo       string      `json:"repo"`
	Executable string      `json:"executable"`
	Session    string      `json:"session"`
	Panes      []herdrPane `json:"panes"`
	path       string
	raw        []byte
}

var herdrID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)
var herdrName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*( [A-Za-z0-9]+){0,3}$`)
var herdrSecret = regexp.MustCompile(`(?i)(password|passwd|secret|token|authorization|bearer|cookie|api[ _-]?key|private[ _-]?key|access[ _-]?key|database_url|sk-[a-z0-9]|gh[pousr]_|github_pat_|AKIA[0-9A-Z]|xox[baprs]-|eyJ[A-Za-z0-9_-]+\.|://[^ /]+:[^ /]+@|[a-z0-9+/=_-]{40,})`)

func herdrFile(path string) []byte {
	if !filepath.IsAbs(path) {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(data) > 65536 || !utf8.Valid(data) {
		return nil
	}
	return data
}

// Pin the allowlist for the lifetime of this listener. Removing or changing
// the private file invalidates existing browser handles immediately.
func loadHerdr(path, repo string) *herdrConfig {
	c := &herdrConfig{path: path, raw: herdrFile(path)}
	d := json.NewDecoder(bytes.NewReader(c.raw))
	d.DisallowUnknownFields()
	if d.Decode(c) != nil || d.Decode(new(any)) != io.EOF || repo == "" || c.Repo != repo ||
		!filepath.IsAbs(c.Executable) || !herdrID.MatchString(c.Session) || len(c.Panes) == 0 {
		return nil
	}
	ids, names := map[string]bool{}, map[string]bool{}
	private := map[string]bool{strings.ToLower(c.Session): true}
	for i := range c.Panes {
		p := &c.Panes[i]
		name := strings.ToLower(p.Name)
		if ids[p.Pane] || names[name] || len(p.Name) > 24 || !herdrName.MatchString(p.Name) || herdrSecret.MatchString(p.Name) {
			return nil
		}
		for _, id := range []string{p.Pane, p.Workspace, p.Terminal, p.Agent} {
			if !herdrID.MatchString(id) {
				return nil
			}
			private[strings.ToLower(id)] = true
		}
		ids[p.Pane], names[name] = true, true
		p.handle = rand.Text()
	}
	for name := range names {
		if private[name] {
			return nil
		}
	}
	return c
}

type herdrOutput struct {
	data  []byte
	limit int
}

func (o *herdrOutput) Write(b []byte) (int, error) {
	if len(b) > o.limit-len(o.data) {
		return 0, io.ErrShortWrite
	}
	o.data = append(o.data, b...)
	return len(b), nil
}

func (c *herdrConfig) run(ctx context.Context, limit int, args ...string) ([]byte, bool) {
	if !bytes.Equal(c.raw, herdrFile(c.path)) {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Executable, append([]string{"--session", c.Session}, args...)...)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
	for _, key := range []string{"HOME", "USER", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	out := &herdrOutput{limit: limit}
	cmd.Stdout = out
	if job.Run(cmd) != nil || ctx.Err() != nil || !bytes.Equal(c.raw, herdrFile(c.path)) {
		return nil, false
	}
	return out.data, true
}

type herdrLive struct {
	herdrBinding
	Status string `json:"agent_status"`
}

func (c *herdrConfig) list(ctx context.Context) map[string]herdrLive {
	data, ok := c.run(ctx, 1<<20, "pane", "list")
	var result struct {
		Result struct{ Panes []herdrLive }
	}
	if !ok || json.Unmarshal(data, &result) != nil || result.Result.Panes == nil {
		return nil
	}
	live := make(map[string]herdrLive)
	for _, p := range result.Result.Panes {
		if _, duplicate := live[p.Pane]; duplicate {
			live[p.Pane] = herdrLive{}
		} else {
			live[p.Pane] = p
		}
	}
	return live
}

func (p herdrPane) state(live map[string]herdrLive) (string, bool) {
	current := live[p.Pane]
	if current.herdrBinding != p.herdrBinding {
		return "unavailable", false
	}
	switch current.Status {
	case "idle", "working", "blocked", "done":
		return current.Status, true
	default:
		return "unknown", false
	}
}

func herdrClean(data []byte) string {
	lines := strings.Split(strings.ToValidUTF8(string(data), "?"), "\n")
	for i, line := range lines {
		if strings.Contains(strings.ToUpper(line), "PRIVATE KEY-----") {
			return "[private key suppressed]"
		}
		if herdrSecret.MatchString(line) || strings.IndexFunc(line, func(r rune) bool {
			return r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r))
		}) >= 0 {
			lines[i] = "[redacted]"
		}
	}
	return strings.Join(lines[max(0, len(lines)-41):], "\n")
}

type herdrTile struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Handle string `json:"handle,omitempty"`
	Prompt bool   `json:"prompt,omitempty"`
}

// Only the operator mux, behind servePrivate, receives the two POST routes.
func registerHerdr(m *http.ServeMux, path, repo string, operator bool) {
	c := loadHerdr(path, repo)
	gate := make(chan struct{}, 1)
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", "application/json")
		if c == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var input struct{ Handle, Text string }
		prompt := r.URL.Path == "/api/herdr/prompt"
		if r.Method == http.MethodPost {
			if !operator || len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != "http://"+r.Host || r.Header.Get("Content-Type") != "application/json" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
			dec.DisallowUnknownFields()
			if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || input.Handle == "" ||
				(!prompt && input.Text != "") || (prompt && !validHerdrPrompt(input.Text)) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		default:
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if r.Method != http.MethodPost {
			live := c.list(ctx)
			rows := make([]herdrTile, 0, len(c.Panes))
			for _, p := range c.Panes {
				state, active := p.state(live)
				row := herdrTile{Name: p.Name, State: state}
				if operator && active {
					row.Handle, row.Prompt = p.handle, p.Prompt
				}
				rows = append(rows, row)
			}
			json.NewEncoder(w).Encode(rows)
			return
		}
		for _, p := range c.Panes {
			if p.handle != input.Handle || (prompt && !p.Prompt) {
				continue
			}
			if _, active := p.state(c.list(ctx)); !active {
				break
			}
			if prompt {
				if _, ok := c.run(ctx, 4096, "agent", "prompt", p.Pane, input.Text); ok {
					json.NewEncoder(w).Encode(map[string]bool{"ok": true})
					return
				}
				break
			}
			data, ok := c.run(ctx, 65536, "pane", "read", "--source", "visible", "--lines", "40", "--format", "text", p.Pane)
			if _, active := p.state(c.list(ctx)); ok && active {
				json.NewEncoder(w).Encode(map[string]string{"text": herdrClean(data)})
				return
			}
			break
		}
		w.WriteHeader(http.StatusConflict)
	}
	m.HandleFunc("GET /api/herdr", handler)
	if operator {
		m.HandleFunc("POST /api/herdr/preview", handler)
		m.HandleFunc("POST /api/herdr/prompt", handler)
	}
}

func validHerdrPrompt(s string) bool {
	return len(s) <= 2048 && strings.TrimSpace(s) != "" && !strings.HasPrefix(strings.TrimSpace(s), "-") &&
		strings.IndexFunc(s, func(r rune) bool { return r == utf8.RuneError || !unicode.IsPrint(r) }) < 0
}
