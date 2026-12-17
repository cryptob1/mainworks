package dashboard

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
)

// Agents is the public summary behind the shared header. Counts describe the
// project file, not availability. Aliases, registry paths and health records
// stay with the private mw agents and mw attention commands.
type Agents struct {
	Name      string `json:"name"`
	Builders  int    `json:"builders"`
	Reviewers int    `json:"reviewers"`
	Registry  bool   `json:"registry"`
}

const fallbackLabel = "Project"

var (
	plainLabel = regexp.MustCompile(`^[\p{L}\p{N}](?:[\p{L}\p{N} ._-]{0,46}[\p{L}\p{N}])?$`)
	// Digests, tokens and similar identifiers can be private even when plain.
	opaqueLabel   = regexp.MustCompile(`^(?:[0-9a-fA-F]{16,}|[A-Za-z0-9_-]{32,})$`)
	genericLabels = map[string]bool{
		"app": true, "bare": true, "checkout": true, "code": true, "default": true, "git": true, "home": true,
		"main": true, "master": true, "mirror": true, "origin": true, "private": true, "project": true,
		"projects": true, "repo": true, "repos": true, "repository": true, "root": true, "secret": true,
		"source": true, "src": true, "temp": true, "test": true, "tmp": true, "work": true, "workspace": true,
	}
)

func publicLabel(s string) bool {
	return plainLabel.MatchString(s) && !opaqueLabel.MatchString(s) && !strings.Contains(s, "..") && !genericLabels[strings.ToLower(s)]
}

// ProjectLabel picks the public display name once at startup. A plain
// MW_PROJECT_NAME wins. Otherwise use the repository folder without .git,
// never its path. Generic or private-looking values become Project.
func ProjectLabel(name, repo string) string {
	if name = strings.TrimSpace(name); publicLabel(name) {
		return name
	}
	if repo != "" {
		if base := strings.TrimSuffix(filepath.Base(repo), ".git"); publicLabel(base) {
			return base
		}
	}
	return fallbackLabel
}

// RegisterAgents publishes the header label and configured pool sizes.
func RegisterAgents(m *http.ServeMux, a Agents) {
	if !publicLabel(a.Name) && a.Name != fallbackLabel {
		a.Name = fallbackLabel
	}
	a.Builders, a.Reviewers = max(a.Builders, 0), max(a.Reviewers, 0)
	body, _ := json.Marshal(a)
	m.HandleFunc("GET /api/project", func(w http.ResponseWriter, r *http.Request) {
		write(w, "application/json", body)
	})
}
