// Package launcher compares the Builder and Code Reviewer commands of a
// project with the launcher copies the running engine releases, and rewrites
// a command onto the released launcher. An installation that points its
// commands at a private copy of the launcher misses every launcher
// improvement the factory delivers, so mw doctor reports such a fork and
// mw release-launchers switches the project to the released copies in one
// transactional policy change. Private prompt additions an operator needs
// are carried through the documented extra-instructions file beside the
// released launcher, never through a fork. See docs/operations.md.
package launcher

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// The launchers the engine releases beside its own executable.
const (
	BuilderName = "mw-launcher-context"
	ReviewName  = "review-launcher"
)

// ReviewReplyName is the shared reviewer verdict module review-launcher
// imports from its own directory.
const ReviewReplyName = "review_reply.py"

// Files are the launcher files a released installation ships beside the mw
// executable: the two launchers the doctor compares and the reviewer verdict
// module review-launcher imports. The release and upgrade tools install all
// three together.
var Files = []string{BuilderName, ReviewName, ReviewReplyName}

// ExtraFileName is the documented extra-instructions file. Both released
// launchers read it from their own directory; an operator writes private
// prompt additions there instead of keeping a forked launcher copy.
const ExtraFileName = "mw-launcher-extra-instructions.md"

// EngineDir reports the directory that holds this engine's released files:
// the directory of the running mw executable, the same layout as
// /srv/mainworks/bin. It returns "" when the executable cannot be resolved,
// so callers report nothing instead of guessing.
func EngineDir() string {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return ""
	}
	return filepath.Dir(exe)
}

// Digest is the sha256 hex of one file, or "" when it cannot be read.
func Digest(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// names are the launcher basenames, longest first.
var names = []string{BuilderName, ReviewName}

// refs lists the launcher paths a command names, in order. A quoted
// REVIEWER_ADAPTER prefix is skipped over: only unquoted splitting happens,
// and a basename match decides, so an adapter wrapper inside quotes is never
// mistaken for a launcher.
func refs(command string) []string {
	var out []string
	for _, tok := range splitQuoted(command) {
		base := filepath.Base(tok)
		for _, name := range names {
			if base == name {
				out = append(out, tok)
			}
		}
	}
	return out
}

// splitQuoted splits on unquoted whitespace only and keeps every separator
// run verbatim as its own piece, so concatenating the pieces reproduces the
// command byte for byte and a rewrite inside one token never merges or
// reflows quoted text. Separator pieces never match a launcher basename, so
// refs ignores them.
func splitQuoted(command string) []string {
	var toks []string
	var cur strings.Builder
	running := false // cur holds a piece: a token run or a separator run
	sep := false     // the current piece is an unquoted separator run
	var quote rune
	flush := func() {
		if running {
			toks = append(toks, cur.String())
			cur.Reset()
			running = false
		}
	}
	for _, r := range command {
		if quote != 0 {
			// Inside quotes nothing splits; every byte stays in the piece.
			cur.WriteRune(r)
			if r == quote {
				quote = 0
			}
			continue
		}
		switch {
		case r == '\'' || r == '"':
			if running && sep {
				flush()
			}
			running, sep = true, false
			cur.WriteRune(r)
			quote = r
		case r == ' ' || r == '\t' || r == '\n':
			if running && !sep {
				flush()
			}
			running, sep = true, true
			cur.WriteRune(r)
		default:
			if running && sep {
				flush()
			}
			running, sep = true, false
			cur.WriteRune(r)
		}
	}
	flush()
	return toks
}

// Finding is one configured command that does not run the released launcher.
type Finding struct {
	Role     string // "Builder" or "Code Reviewer"
	Kind     string // "fork" or "custom"
	Path     string // the launcher path the command runs ("" for custom)
	Digest   string // its sha256 ("" when unreadable)
	Released string // the released launcher for the running engine
}

// Switchable reports whether release-launchers can rewrite this command.
func (f Finding) Switchable() bool { return f.Kind == "fork" }

// Summary is the plain doctor statement for this finding: what the project
// runs, what the running engine releases, and the supported way forward.
func (f Finding) Summary() string {
	if f.Kind == "custom" {
		return fmt.Sprintf("The %s command does not name a launcher copy, so it is not the launcher this engine releases (%s). Point it at the released launcher; carry private prompt additions through the documented %s file beside it, not through a fork.",
			f.Role, f.Released, ExtraFileName)
	}
	return fmt.Sprintf("The %s command runs a private copy of the launcher at %s (sha256 %.12s…), not the released launcher for this engine (%s, sha256 %.12s…), so this installation misses every launcher improvement the factory delivers. Preview the switch with mw release-launchers and apply it with mw release-launchers apply; the previous commands stay recorded for rollback.",
		f.Role, f.Path, f.Digest, f.Released, Digest(f.Released))
}

// released digests one released launcher per name. Missing, unreadable or
// non-regular released files produce an empty digest and silence every
// check: without the engine's own copy there is nothing to compare against.
func released(dir string) (map[string]string, error) {
	if dir == "" {
		return nil, errors.New("no engine directory")
	}
	out := make(map[string]string, len(names))
	for _, name := range names {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() {
			return nil, errors.New("the engine releases no " + name + " in " + dir)
		}
		d := Digest(filepath.Join(dir, name))
		if d == "" {
			return nil, errors.New("the released " + name + " in " + dir + " cannot be read")
		}
		out[name] = d
	}
	return out, nil
}

// Findings reports one plain finding per configured command that is not the
// released launcher for the running engine. It reports nothing when either
// command is empty, or when the running engine ships no readable released
// launcher copies in dir, because there is nothing to compare against.
func Findings(builder, review, dir string) []Finding {
	rel, err := released(dir)
	if err != nil {
		return nil
	}
	var out []Finding
	check := func(role, command string) {
		if strings.TrimSpace(command) == "" {
			return
		}
		rs := refs(command)
		if len(rs) == 0 {
			// The custom branch names the released launcher this role is
			// meant to run: mw-launcher-context for the Builder,
			// review-launcher for the Code Reviewer.
			name := BuilderName
			if role == "Code Reviewer" {
				name = ReviewName
			}
			out = append(out, Finding{Role: role, Kind: "custom",
				Released: filepath.Join(dir, name)})
			return
		}
		for _, r := range rs {
			name := filepath.Base(r)
			if Digest(r) == rel[name] {
				continue
			}
			out = append(out, Finding{Role: role, Kind: "fork", Path: r,
				Digest:   Digest(r),
				Released: filepath.Join(dir, name)})
			return
		}
	}
	check("Builder", builder)
	check("Code Reviewer", review)
	return out
}

// Retarget rewrites one command onto the released launchers in dir: every
// token that names a launcher copy other than the released one is replaced
// by the released path; everything else, including quoted adapters, env
// prefixes and chained commands, is preserved byte for byte. It fails when
// the engine releases no readable copies, or when the command names no
// launcher at all, because a custom wrapper has no token to retarget.
func Retarget(command, dir string) (string, bool, error) {
	rel, err := released(dir)
	if err != nil {
		return "", false, err
	}
	toks := splitQuoted(command)
	changed := false
	for i, tok := range toks {
		base := filepath.Base(tok)
		for _, name := range names {
			if base != name {
				continue
			}
			if Digest(tok) == rel[name] {
				continue
			}
			toks[i] = filepath.Join(dir, name)
			changed = true
		}
	}
	if !changed {
		// A custom wrapper cannot be retargeted; report it as such.
		if len(refs(command)) == 0 {
			return "", false, errors.New("the command names no launcher token to retarget")
		}
		return command, false, nil
	}
	// The pieces include the separator runs verbatim, so plain
	// concatenation preserves the command byte for byte outside the
	// retargeted launcher tokens.
	var b strings.Builder
	for _, tok := range toks {
		b.WriteString(tok)
	}
	return b.String(), true, nil
}
