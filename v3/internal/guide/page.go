// Package guide renders the versioned feature register and architecture.
package guide

import (
	"embed"
	"html/template"
	"net/http"
	"strings"
)

//go:embed SPEC.md page.html
var files embed.FS
var page = template.Must(template.ParseFS(files, "page.html"))

type feature struct{ ID, Question, Name, Component, Decision, Check, Scope string }

func register() []feature {
	b, _ := files.ReadFile("SPEC.md")
	var rows []feature
	for _, line := range strings.Split(string(b), "\n") {
		c := strings.Split(strings.Trim(line, "| "), " | ")
		if len(c) == 7 && c[0] != "#" {
			rows = append(rows, feature{c[0], c[1], c[2], c[3], c[4], c[5], c[6]})
		}
	}
	return rows
}
func Page(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	page.Execute(w, struct {
		Arch, Overview bool
		Rows           []feature
	}{r.URL.Path == "/architecture", r.URL.Path == "/help", register()})
}
