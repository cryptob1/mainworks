package main

// mw docs plan proposes foundational project documents for a new or a
// migrating installation. It reads committed files on approved main of the
// repository bound by MW_PROJECT through Git, never a working tree, and
// writes a private plan with drafts for missing guides to a new or empty
// directory. It starts no provider, opens no ledger, runs nothing from the
// project and changes no checkout, policy or shared guidance.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"mainworks.local/v3/internal/design"
	"mainworks.local/v3/internal/runner"
)

const (
	docsUsage      = "mw docs plan -out DIR"
	docsReadLimit  = 256 << 10
	docsIndexLimit = 16 << 10
)

type docsGuide struct {
	Key, Path, Title, About, Update string
	Alternates                      []string
}

// docsGuides lists the foundational guides in plan order. A path ending in
// "/" names the Markdown files directly inside that directory.
var docsGuides = []docsGuide{
	{Key: "index", Path: "AGENTS.md", Title: "Agent index", About: "the short index of project guides", Update: "a guide is added, renamed or removed"},
	{Key: "product", Path: "docs/product.md", Title: "Product", About: "what the project builds, for whom and why", Update: "goals, users or priorities change",
		Alternates: []string{"docs/founder-trust-brief.md", "docs/PRODUCT.md", "PRODUCT.md", "docs/vision.md", "docs/prd.md", "docs/product-spec.md", "docs/spec.md"}},
	{Key: "design", Path: design.Path, Title: "Design", About: "the Presidential UX design principle with one concrete example per rule from this project's own screens", Update: "a screen changes or a design rule is added",
		Alternates: design.Alternates},
	{Key: "security", Path: "docs/SECURITY.md", Title: "Security", About: "the threat model, boundaries and secrets handling", Update: "a boundary, threat or secret-handling rule changes"},
	{Key: "architecture", Path: "docs/architecture.md", Title: "Architecture", About: "components, boundaries and data flow", Update: "components, data stores or their boundaries change",
		Alternates: []string{"ARCHITECTURE.md", "docs/design.md", "docs/overview.md"}},
	{Key: "workflows", Path: "docs/workflows.md", Title: "Workflows", About: "how to build, test and submit changes", Update: "build, test, review or release steps change",
		Alternates: []string{"CONTRIBUTING.md", "docs/contributing.md", "docs/development.md"}},
	{Key: "invariants", Path: "docs/invariants.md", Title: "Invariants", About: "rules that must never break and the tests that enforce them", Update: "a rule that must never break is added, changed or retired",
		Alternates: []string{"docs/principles.md", "docs/rules.md"}},
	{Key: "decisions", Path: "docs/decisions/", Title: "Decisions", About: "significant decisions and what would reverse them", Update: "a significant decision is made or reversed",
		Alternates: []string{"docs/adr/", "docs/adrs/", "doc/adr/", "docs/decision-records/"}},
}

var docsStates = map[string]string{"present": "present", "alternate": "kept under another name", "draft": "missing, drafted", "blocked": "blocked, not read"}

// docsEntry is the plan for one guide. State is present, alternate (only
// another recognized name exists), draft or blocked (the guide path holds a
// symlink or another entry that is not a regular file).
type docsEntry struct {
	Key      string   `json:"key"`
	Title    string   `json:"title"`
	Path     string   `json:"path"`
	State    string   `json:"state"`
	Existing []string `json:"existing,omitempty"`
	Research []string `json:"research,omitempty"`
	NotRead  []string `json:"not_read,omitempty"`
	Draft    string   `json:"draft,omitempty"`
	Owner    string   `json:"owner"`
	Update   string   `json:"update_when"`
	Sources  []string `json:"sources"`
	Actions  []string `json:"actions"`
	Unknowns []string `json:"unknowns"`
	guide    docsGuide
}

type docsUnit struct {
	Manifest string   `json:"manifest"`
	Name     string   `json:"name,omitempty"`
	Scripts  []string `json:"scripts,omitempty"`
}

// docsFacts are read from committed paths and a few named manifests only.
type docsFacts struct {
	Title       string     `json:"readme_title,omitempty"`
	Directories []string   `json:"directories"`
	Units       []docsUnit `json:"build_units"`
	Entrypoints []string   `json:"entrypoints"`
	TestFiles   int        `json:"test_files"`
	Tests       []string   `json:"test_examples"`
	TestDirs    []string   `json:"test_directories"`
	CI          []string   `json:"ci"`
	NotRead     []string   `json:"not_read"`
}

type docsPlan struct {
	Revision  string      `json:"revision"`
	Documents []docsEntry `json:"documents"`
	Facts     docsFacts   `json:"facts"`
}

// docsCommand runs mw docs plan -out DIR. It opens no ledger and starts no provider.
func docsCommand(w io.Writer, args []string) error {
	if len(args) == 0 || args[0] != "plan" {
		return errors.New(docsUsage)
	}
	flags := flag.NewFlagSet("docs plan", flag.ContinueOnError)
	out := flags.String("out", "", "new or empty private directory for the plan")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *out == "" || flags.NArg() != 0 {
		return errors.New(docsUsage)
	}
	p, _, err := runner.Load(os.Getenv("MW_PROJECT"))
	if err != nil {
		return err
	}
	ctx := context.Background()
	if err = docsOutsideCheckout(ctx, *out); err != nil {
		return err
	}
	rev, err := p.Base(ctx)
	if err != nil {
		return err
	}
	plan, dir, err := planDocs(ctx, p.Repo, rev, *out)
	if err != nil {
		return err
	}
	n := map[string]int{}
	for _, e := range plan.Documents {
		n[e.State]++
	}
	fmt.Fprintf(w, "Docs plan for main %s: %d present, %d under another name, %d drafted, %d blocked. Next: read %s.\n",
		rev, n["present"], n["alternate"], n["draft"], n["blocked"], filepath.Join(dir, "plan.md"))
	return nil
}

// docsOutsideCheckout refuses an output path inside any Git working tree,
// so the plan can never land in the source checkout.
func docsOutsideCheckout(ctx context.Context, out string) error {
	dir, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	for {
		if _, err := os.Lstat(dir); err == nil || filepath.Dir(dir) == dir {
			break
		}
		dir = filepath.Dir(dir)
	}
	if top, err := docsGit(ctx, dir, "rev-parse", "--show-toplevel"); err == nil {
		return fmt.Errorf("-out %s is inside the Git checkout %s. Nothing was written. Choose a private directory outside any checkout", out, strings.TrimSpace(string(top)))
	}
	return nil
}

// planDocs writes the plan for rev of repo to out and returns it with the
// absolute output directory. Nothing outside out is written.
func planDocs(ctx context.Context, repo, rev, out string) (docsPlan, string, error) {
	if rev == "" || strings.HasPrefix(rev, "-") {
		return docsPlan{}, "", errors.New("the approved main revision is unknown")
	}
	t, err := loadDocsTree(ctx, repo, rev)
	if err != nil {
		return docsPlan{}, "", err
	}
	dir, err := docsPrepareOut(out, repo)
	if err != nil {
		return docsPlan{}, "", err
	}
	plan := t.plan()
	files := docsRender(&plan)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err = docsWrite(dir, name, files[name]); err != nil {
			return plan, dir, err
		}
	}
	return plan, dir, nil
}

// docsPrepareOut accepts only a new or empty directory outside the
// repository and makes it private.
func docsPrepareOut(out, repo string) (string, error) {
	dir, err := filepath.Abs(out)
	if err != nil {
		return "", err
	}
	if root, err := filepath.Abs(repo); err == nil {
		if rel, err := filepath.Rel(root, dir); err == nil && (rel == "." || filepath.IsLocal(rel)) {
			return "", fmt.Errorf("-out %s is inside the repository %s. Nothing was written. Choose a private directory outside it", out, repo)
		}
	}
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return dir, os.Mkdir(dir, 0o700)
	case err != nil:
		return "", err
	case !info.IsDir():
		return "", fmt.Errorf("-out %s is not a directory. Nothing was written. Choose a new or empty directory", out)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	if len(entries) > 0 {
		return "", fmt.Errorf("-out %s is not empty. Nothing was written. Choose a new or empty directory", out)
	}
	return dir, os.Chmod(dir, 0o700)
}

// docsWrite creates one private file and never replaces an existing one.
func docsWrite(dir, name string, data []byte) error {
	target := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

type docsBlob struct {
	mode, oid string
	size      int64
}

type docsTree struct {
	ctx       context.Context
	repo, rev string
	files     map[string]docsBlob
	paths     []string
}

func docsGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// loadDocsTree lists every committed entry at rev. Only Git objects are
// read, so the working tree and untracked files never reach the plan.
func loadDocsTree(ctx context.Context, repo, rev string) (*docsTree, error) {
	out, err := docsGit(ctx, repo, "ls-tree", "-r", "-l", "-z", "--full-tree", rev)
	if err != nil {
		return nil, err
	}
	t := &docsTree{ctx: ctx, repo: repo, rev: rev, files: map[string]docsBlob{}}
	for _, record := range strings.Split(string(out), "\x00") {
		meta, name, ok := strings.Cut(record, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 4 {
			continue
		}
		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			size = -1
		}
		t.files[name] = docsBlob{mode: fields[0], oid: fields[2], size: size}
		t.paths = append(t.paths, name)
	}
	slices.Sort(t.paths)
	return t, nil
}

func (t *docsTree) regular(p string) bool {
	f, ok := t.files[p]
	return ok && (f.mode == "100644" || f.mode == "100755")
}

// read returns a committed regular file of at most 256 KiB. Symlinks,
// submodules and larger files are never read.
func (t *docsTree) read(p string) ([]byte, bool) {
	if !t.regular(p) || t.files[p].size < 0 || t.files[p].size > docsReadLimit {
		return nil, false
	}
	data, err := docsGit(t.ctx, t.repo, "cat-file", "blob", t.files[p].oid)
	return data, err == nil
}

// match returns the regular files and the other entries committed for a
// guide path. A path ending in "/" names the Markdown files directly in it.
func (t *docsTree) match(spec string) (found, other []string) {
	dir, isDir := strings.CutSuffix(spec, "/")
	if _, ok := t.files[dir]; ok {
		if !isDir && t.regular(dir) {
			return []string{dir}, nil
		}
		return nil, []string{dir}
	}
	if !isDir {
		return nil, nil
	}
	for _, p := range t.paths {
		name, ok := strings.CutPrefix(p, spec)
		if !ok || strings.Contains(name, "/") || !strings.HasSuffix(name, ".md") {
			continue
		}
		if t.regular(p) {
			found = append(found, p)
		} else {
			other = append(other, p)
		}
	}
	return found, other
}

func docsKind(mode string) string {
	switch mode {
	case "120000":
		return "symlink"
	case "160000":
		return "submodule"
	}
	return "mode " + mode
}

func docsIsTest(p string) bool {
	base := path.Base(p)
	return strings.HasSuffix(base, "_test.go") || strings.HasSuffix(base, "_test.py") ||
		strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py") ||
		strings.Contains(base, ".test.") || strings.Contains(base, ".spec.")
}

func docsIsCI(p string) bool {
	return p == ".gitlab-ci.yml" || p == ".circleci/config.yml" ||
		strings.HasPrefix(p, ".github/workflows/") && (strings.HasSuffix(p, ".yml") || strings.HasSuffix(p, ".yaml"))
}

func docsIsEntry(p string) bool {
	base := path.Base(p)
	return base == "main.go" || path.Dir(p) == "src" && (strings.HasPrefix(base, "index.") || strings.HasPrefix(base, "main."))
}

// docsClean keeps committed names printable on one Markdown line.
func docsClean(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '`' || r == '|' {
			return -1
		}
		return r
	}, s))
	if r := []rune(s); len(r) > 200 {
		return string(r[:200])
	}
	return s
}

// facts reads committed paths and a few named manifests. No other content
// is read, so nothing private reaches the plan from arbitrary paths.
func (t *docsTree) facts() docsFacts {
	f := docsFacts{Directories: []string{}, Units: []docsUnit{}, Entrypoints: []string{}, Tests: []string{}, TestDirs: []string{}, CI: []string{}, NotRead: []string{}}
	if data, ok := t.read("README.md"); ok {
		for _, line := range strings.Split(string(data), "\n") {
			if title, ok := strings.CutPrefix(strings.TrimSpace(line), "# "); ok {
				f.Title = docsClean(title)
				break
			}
		}
	}
	for _, p := range t.paths {
		if dir, _, ok := strings.Cut(p, "/"); ok && !slices.Contains(f.Directories, docsClean(dir)) {
			f.Directories = append(f.Directories, docsClean(dir))
		}
		if !t.regular(p) {
			f.NotRead = append(f.NotRead, docsClean(p)+" ("+docsKind(t.files[p].mode)+")")
			continue
		}
		if strings.Contains("/"+p, "/node_modules/") || strings.Contains("/"+p, "/vendor/") {
			continue
		}
		switch path.Base(p) {
		case "go.mod":
			f.Units = append(f.Units, docsUnit{Manifest: docsClean(p), Name: t.goModule(p)})
		case "package.json":
			f.Units = append(f.Units, t.npmUnit(p))
		case "pyproject.toml", "setup.py", "Cargo.toml", "Gemfile", "pom.xml", "build.gradle", "Makefile":
			f.Units = append(f.Units, docsUnit{Manifest: docsClean(p)})
		}
		if docsIsTest(p) {
			f.TestFiles++
			if len(f.Tests) < 15 {
				f.Tests = append(f.Tests, docsClean(p))
			}
			if d := docsClean(path.Dir(p)); len(f.TestDirs) < 15 && !slices.Contains(f.TestDirs, d) {
				f.TestDirs = append(f.TestDirs, d)
			}
		}
		if docsIsCI(p) {
			f.CI = append(f.CI, docsClean(p))
		}
		if docsIsEntry(p) && len(f.Entrypoints) < 15 {
			f.Entrypoints = append(f.Entrypoints, docsClean(p))
		}
	}
	slices.Sort(f.Directories)
	slices.Sort(f.TestDirs)
	return f
}

func (t *docsTree) goModule(p string) string {
	data, _ := t.read(p)
	for _, line := range strings.Split(string(data), "\n") {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return docsClean(strings.Trim(strings.TrimSpace(name), `"`))
		}
	}
	return ""
}

// npmUnit keeps the package name and script names, never script bodies.
func (t *docsTree) npmUnit(p string) docsUnit {
	u := docsUnit{Manifest: docsClean(p)}
	data, _ := t.read(p)
	var pkg struct {
		Name    string                     `json:"name"`
		Scripts map[string]json.RawMessage `json:"scripts"`
	}
	if json.Unmarshal(data, &pkg) != nil {
		return u
	}
	u.Name = docsClean(pkg.Name)
	for name := range pkg.Scripts {
		if docsClean(name) == name && name != "" && !strings.ContainsAny(name, " \"'$\\") {
			u.Scripts = append(u.Scripts, name)
		}
	}
	slices.Sort(u.Scripts)
	return u
}

type docsOwner struct {
	pattern string
	owners  []string
}

// owners reads the first CODEOWNERS file in GitHub's lookup order.
func (t *docsTree) owners() ([]docsOwner, string) {
	for _, p := range []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"} {
		data, ok := t.read(p)
		if !ok {
			continue
		}
		var rules []docsOwner
		for _, line := range strings.Split(string(data), "\n") {
			line, _, _ = strings.Cut(line, "#")
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			rule := docsOwner{pattern: fields[0]}
			for _, owner := range fields[1:] {
				rule.owners = append(rule.owners, docsClean(owner))
			}
			rules = append(rules, rule)
		}
		return rules, p
	}
	return nil, ""
}

// docsOwnerFor applies CODEOWNERS rules to one path. The last match wins.
func docsOwnerFor(rules []docsOwner, target string) string {
	owner := ""
	for _, r := range rules {
		if docsOwnerMatch(r.pattern, target) {
			owner = strings.Join(r.owners, " ")
		}
	}
	return owner
}

func docsOwnerMatch(pattern, target string) bool {
	anchored := strings.HasPrefix(pattern, "/")
	pattern = strings.Trim(pattern, "/")
	if pattern == "*" || pattern == "**" {
		return true
	}
	candidates := []string{target}
	if !anchored && !strings.Contains(pattern, "/") {
		parts := strings.Split(target, "/")
		for i := 1; i < len(parts); i++ {
			candidates = append(candidates, strings.Join(parts[i:], "/"))
		}
	}
	for _, c := range candidates {
		for d := c; d != "."; d = path.Dir(d) {
			if ok, _ := path.Match(pattern, d); ok {
				return true
			}
		}
	}
	return false
}

// entry finds a guide and its recognized alternates and plans the next step.
func (t *docsTree) entry(g docsGuide, f docsFacts) docsEntry {
	e := docsEntry{Key: g.Key, Title: g.Title, Path: g.Path, Update: g.Update, Sources: []string{}, Actions: []string{}, Unknowns: []string{}, guide: g}
	found, other := t.match(g.Path)
	e.Existing, e.NotRead = found, other
	for _, alt := range g.Alternates {
		altFound, altOther := t.match(alt)
		e.NotRead = append(e.NotRead, altOther...)
		for _, p := range altFound {
			if g.Key == "product" && p != "docs/founder-trust-brief.md" {
				if data, ok := t.read(p); ok && strings.Contains(strings.ToLower(string(data)), "competitor research") {
					e.Research = append(e.Research, p)
					continue
				}
			}
			e.Existing = append(e.Existing, p)
		}
	}
	switch {
	case len(found) > 0:
		e.State = "present"
		e.Actions = append(e.Actions, "Keep "+docsCode(e.Existing)+" unchanged.")
	case len(other) > 0:
		e.State = "blocked"
		e.Actions = append(e.Actions, docsCode(other)+" is not a regular file, so it was not read and nothing was drafted over it. Replace it with a committed regular file through gated work.")
	case len(e.Existing) > 0:
		e.State = "alternate"
		e.Actions = append(e.Actions, "Keep "+docsCode(e.Existing)+" unchanged. Link "+docsCode(e.Existing[:1])+" from AGENTS.md instead of copying it into "+docsCode([]string{g.Path})+".")
	default:
		e.State = "draft"
		e.Draft = "drafts/" + g.Path
		if strings.HasSuffix(g.Path, "/") {
			e.Draft += "README.md"
		}
		e.Actions = append(e.Actions, "Review "+docsCode([]string{e.Draft})+", resolve every UNKNOWN line, then submit it through gated work.")
	}
	if slices.Contains(e.Existing, "docs/founder-trust-brief.md") {
		e.Actions = append(e.Actions, "Treat `docs/founder-trust-brief.md` as the authoritative product input.")
	}
	// Work 6393: an existing design document that does not yet carry the
	// Presidential UX principle is extended, never silently dropped.
	if g.Key == "design" && len(e.Existing) > 0 {
		if data, ok := t.read(e.Existing[0]); ok && !design.Carries(string(data)) {
			e.Actions = append(e.Actions, docsCode(e.Existing[:1])+" does not yet carry the Presidential UX design principle. Add it verbatim at the top, with one concrete example per rule taken from this project's own screens.")
		}
	}
	for _, p := range e.Research {
		e.Actions = append(e.Actions, docsCode([]string{p})+" is marked competitor research. Read it as background, never as product direction.")
	}
	if len(e.NotRead) > len(other) {
		e.Actions = append(e.Actions, docsCode(e.NotRead[len(other):])+" was not read because it is not a regular file.")
	}
	sources := append(append([]string{}, e.Existing...), e.Research...)
	switch g.Key {
	case "product":
		if t.regular("README.md") {
			sources = append(sources, "README.md")
		}
	case "architecture", "workflows":
		for _, u := range f.Units {
			sources = append(sources, u.Manifest)
		}
		if g.Key == "architecture" {
			sources = append(sources, f.Entrypoints...)
		} else {
			sources = append(append(sources, f.CI...), f.TestDirs...)
		}
	case "invariants":
		sources = append(sources, f.TestDirs...)
	}
	e.Sources = docsUnique(sources)
	return e
}

// link is the path AGENTS.md should point to for this guide, if any.
func (e docsEntry) link() string {
	if e.State == "present" || e.State == "draft" {
		return e.Path
	}
	if len(e.Existing) > 0 {
		return e.Existing[0]
	}
	return ""
}

func (t *docsTree) plan() docsPlan {
	plan := docsPlan{Revision: t.rev, Facts: t.facts()}
	rules, source := t.owners()
	for _, g := range docsGuides {
		e := t.entry(g, plan.Facts)
		target := e.link()
		if target == "" {
			target = e.Path
		}
		if strings.HasSuffix(target, "/") {
			target += "README.md"
		}
		if e.Owner = docsOwnerFor(rules, target); e.Owner == "" {
			e.Owner = "UNKNOWN: no CODEOWNERS entry covers " + docsClean(target) + ". Name an owner before merging."
		} else {
			e.Sources = docsUnique(append(e.Sources, source))
		}
		plan.Documents = append(plan.Documents, e)
	}
	t.indexActions(&plan)
	return plan
}

// indexActions keeps AGENTS.md a short index that links every guide.
func (t *docsTree) indexActions(plan *docsPlan) {
	idx := &plan.Documents[0]
	var links []string
	for _, e := range plan.Documents[1:] {
		if l := e.link(); l != "" {
			links = append(links, l)
		}
	}
	idx.Sources = docsUnique(append(idx.Sources, links...))
	if idx.State != "present" {
		return
	}
	data, ok := t.read("AGENTS.md")
	if !ok {
		idx.Actions = append(idx.Actions, "AGENTS.md is larger than 256 KiB and was not read. Keep it a short index of the guides.")
		return
	}
	if len(data) > docsIndexLimit {
		idx.Actions = append(idx.Actions, fmt.Sprintf("AGENTS.md has %d KiB. Keep it a short index: move detail into the guides through gated work.", len(data)>>10))
	}
	for _, l := range links {
		if !strings.Contains(string(data), strings.TrimSuffix(l, "/")) {
			idx.Actions = append(idx.Actions, "Add a link to "+docsCode([]string{l})+" in AGENTS.md.")
		}
	}
}

// docsRender returns the drafts, plan.md and plan.json, and records the
// unknowns each draft marks.
func docsRender(plan *docsPlan) map[string][]byte {
	files := map[string][]byte{}
	for i := range plan.Documents {
		e := &plan.Documents[i]
		if e.State == "draft" {
			text := docsDraft(*e, *plan)
			files[e.Draft] = []byte(text)
			e.Unknowns = docsUnknowns(text)
		}
		if strings.HasPrefix(e.Owner, "UNKNOWN:") && !slices.Contains(e.Unknowns, e.Owner) {
			e.Unknowns = append(e.Unknowns, e.Owner)
		}
	}
	files["plan.md"] = []byte(docsMarkdown(*plan))
	data, _ := json.MarshalIndent(plan, "", "  ")
	files["plan.json"] = append(data, '\n')
	return files
}

func docsUnknowns(text string) []string {
	out := []string{}
	for _, line := range strings.Split(text, "\n") {
		if i := strings.Index(line, "UNKNOWN:"); i >= 0 && !slices.Contains(out, strings.TrimSpace(line[i:])) {
			out = append(out, strings.TrimSpace(line[i:]))
		}
	}
	return out
}

func docsUnique(list []string) []string {
	out := []string{}
	for _, s := range list {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func docsCode(paths []string) string {
	quoted := make([]string, len(paths))
	for i, p := range paths {
		quoted[i] = "`" + docsClean(p) + "`"
	}
	return strings.Join(quoted, ", ")
}

func docsCodes(items []string, suffix string) []string {
	out := []string{}
	for _, item := range items {
		if item != "." {
			item += suffix
		}
		out = append(out, "`"+item+"`")
	}
	return out
}

func docsSources(sources []string) string {
	if len(sources) == 0 {
		return "none at this revision."
	}
	return docsCode(sources) + "."
}

// docsCommands lists build and test commands that committed manifests support.
func docsCommands(units []docsUnit) []string {
	cmds := []string{}
	for _, u := range units {
		dir := path.Dir(u.Manifest)
		switch path.Base(u.Manifest) {
		case "go.mod":
			cmds = append(cmds, fmt.Sprintf("`go test ./...` in `%s` (from `%s`).", dir, u.Manifest))
		case "package.json":
			for _, s := range u.Scripts {
				if s == "build" || s == "test" || s == "lint" || s == "check" {
					cmds = append(cmds, fmt.Sprintf("`npm run %s` in `%s` (script in `%s`).", s, dir, u.Manifest))
				}
			}
		default:
			cmds = append(cmds, fmt.Sprintf("UNKNOWN: build and test commands for `%s`.", u.Manifest))
		}
	}
	return cmds
}

// docsDraft writes one missing guide from facts on main. Every claim without
// support in committed sources is marked UNKNOWN.
func docsDraft(e docsEntry, plan docsPlan) string {
	f := plan.Facts
	var b strings.Builder
	title := e.Title
	if e.Key == "index" {
		title = "Working on this project"
		if f.Title != "" {
			title = "Working on " + f.Title
		}
	}
	fmt.Fprintf(&b, "# %s\n\n> Draft from `mw docs plan` at main %s. Review every line before submitting. Lines marked UNKNOWN have no support in committed sources.\n\n", title, plan.Revision)
	list := func(heading string, items []string, missing string) {
		fmt.Fprintf(&b, "## %s\n\n", heading)
		if len(items) == 0 {
			b.WriteString("UNKNOWN: " + missing + "\n\n")
			return
		}
		for _, item := range items {
			b.WriteString("- " + item + "\n")
		}
		b.WriteString("\n")
	}
	switch e.Key {
	case "index":
		b.WriteString("Keep this file a short index. Read the guide that matches your change before editing. Link to guides instead of copying them here.\n\n")
		for _, d := range plan.Documents[1:] {
			if l := d.link(); l != "" {
				fmt.Fprintf(&b, "- [%s](%s): %s.\n", d.Title, docsClean(l), d.guide.About)
			}
		}
		b.WriteString("\n")
	case "product":
		b.WriteString("## What the product is\n\n")
		if f.Title != "" {
			fmt.Fprintf(&b, "README.md names the project \"%s\".\n\n", f.Title)
		}
		b.WriteString("UNKNOWN: who uses the product and the outcome it promises them.\n\nUNKNOWN: what the product deliberately does not do.\n\n")
		if len(e.Research) > 0 {
			var inputs []string
			for _, p := range e.Research {
				inputs = append(inputs, docsCode([]string{p})+" is marked competitor research. It is background, not product direction.")
			}
			list("Inputs", inputs, "")
		}
	case "design":
		// Work 6393: the principle is stated first, in the owner's terms,
		// and each rule gets one concrete example from this project's own
		// screens. The UNKNOWN lines make the concrete examples explicit.
		b.WriteString(design.Statement() + "\n\nThis principle is the first principle of this project's design. It is standard for every app a Mainworks factory builds; the examples below make it concrete for this project.\n\n")
		for i := range design.Rules {
			fmt.Fprintf(&b, "UNKNOWN: one concrete example of rule %d on this project's own screens.\n\n", i+1)
		}
		b.WriteString("Keep every example tied to a screen this project actually ships, ordered by how often the screen is used.\n\n")
	case "security":
		b.WriteString("## Threat model and boundaries\n\nUNKNOWN: the trust boundaries, what is untrusted on each side and the secrets handling rules. Never record a secret or a private hostname here.\n\n")
		list("Where the code draws boundaries", docsCodes(f.Entrypoints, ""), "no committed entry point was recognized.")
	case "architecture":
		list("Components", docsCodes(f.Directories, "/"), "this revision has no committed directories.")
		b.WriteString("UNKNOWN: what each component owns and how the components communicate.\n\n")
		units := []string{}
		for _, u := range f.Units {
			line := docsCode([]string{u.Manifest})
			if u.Name != "" {
				line += " declares `" + u.Name + "`"
			}
			units = append(units, line)
		}
		list("Build units", units, "no build manifest is committed.")
		list("Entry points", docsCodes(f.Entrypoints, ""), "no entry point was recognized.")
		b.WriteString("## Data and external services\n\nUNKNOWN: data stores, external services and the credentials they need. Never record credentials here.\n\n")
	case "workflows":
		list("Build and test", docsCommands(f.Units), "no build or test command could be read from committed manifests.")
		tests := docsCodes(f.Tests, "")
		if f.TestFiles > len(f.Tests) {
			tests = append(tests, fmt.Sprintf("%d more committed test files.", f.TestFiles-len(f.Tests)))
		}
		list("Tests", tests, "no committed test files were found.")
		list("Continuous integration", docsCodes(f.CI, ""), "no CI configuration is committed.")
		b.WriteString("## Submitting changes\n\nChanges reach main only through Mainworks gated work: checks, independent review and validation run before merge.\n\nUNKNOWN: release and deployment steps outside the Mainworks gates.\n\n")
	case "invariants":
		b.WriteString("## Rules that must never break\n\nUNKNOWN: no invariants are recorded in committed sources. List each rule with the test that enforces it.\n\n")
		list("Where tests can enforce them", docsCodes(f.TestDirs, "/"), "no committed test files were found.")
	case "decisions":
		b.WriteString("Record each significant decision as `docs/decisions/NNNN-short-title.md` with its context, the decision, the alternatives considered and what would justify reversing it.\n\nUNKNOWN: no decisions are recorded at this revision.\n\n")
	}
	fmt.Fprintf(&b, "## Maintenance\n\n- Owner: %s\n- Update when %s.\n- Sources: %s\n", e.Owner, e.Update, docsSources(e.Sources))
	return b.String()
}

// docsMarkdown renders the reviewable plan.
func docsMarkdown(plan docsPlan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Foundational documents plan\n\nMain revision: `%s`\n\n", plan.Revision)
	b.WriteString("This plan is private. It was built from committed files at this revision only, never from a working tree, and no project command ran. It did not edit the checkout, the ledger, the project policy or the shared guidance. Existing documents stay as they are and are linked, not copied. Drafts exist only for missing guides.\n\n")
	b.WriteString("| Guide | Path | State | Owner |\n|---|---|---|---|\n")
	for _, e := range plan.Documents {
		fmt.Fprintf(&b, "| %s | `%s` | %s | %s |\n", e.Title, e.Path, docsStates[e.State], e.Owner)
	}
	drafts, guidance, unknowns := []string{}, []string{}, []string{}
	for _, e := range plan.Documents {
		fmt.Fprintf(&b, "\n## %s\n\n", e.Title)
		if len(e.Existing) > 0 {
			fmt.Fprintf(&b, "Existing: %s\n\n", docsCode(e.Existing))
		}
		if e.Draft != "" {
			fmt.Fprintf(&b, "Draft: `%s`\n\n", e.Draft)
			drafts = append(drafts, strings.TrimPrefix(e.Draft, "drafts/"))
		}
		for _, a := range e.Actions {
			fmt.Fprintf(&b, "- %s\n", a)
		}
		fmt.Fprintf(&b, "\nOwner: %s\n\nUpdate when %s.\n\nSources: %s\n", e.Owner, e.Update, docsSources(e.Sources))
		if l := e.link(); l != "" && e.Key != "index" && !strings.HasSuffix(l, "/") {
			guidance = append(guidance, docsClean(l))
		}
		for _, u := range e.Unknowns {
			unknowns = append(unknowns, fmt.Sprintf("`%s`: %s", e.Path, u))
		}
	}
	b.WriteString("\n## Unknowns\n\n")
	if len(unknowns) == 0 {
		b.WriteString("None.\n")
	}
	for _, u := range unknowns {
		b.WriteString("- " + u + "\n")
	}
	if len(plan.Facts.NotRead) > 0 {
		b.WriteString("\n## Not read\n\nThese committed entries are symlinks, submodules or other entries that are not regular files. Their targets and contents were never read.\n\n")
		for _, p := range plan.Facts.NotRead {
			b.WriteString("- " + p + "\n")
		}
	}
	b.WriteString("\n## Submit, verify and opt in\n\n1. Review each draft under `drafts/`. Resolve or delete every UNKNOWN line, and keep only facts you can point to in committed sources or tests.\n")
	if len(drafts) > 0 {
		rev := plan.Revision
		if len(rev) > 12 {
			rev = rev[:12]
		}
		fmt.Fprintf(&b, "2. Submit the reviewed text as ordinary gated work, for example:\n\n   ```sh\n   mw add -title \"Add foundational project documents\" -criteria \"Add %s with the reviewed text from the docs plan for main %s. Link them from AGENTS.md. Keep existing documents unchanged.\"\n   ```\n\n   Or hand the goal to the Lead with `mw goal`. Checks, independent review and validation run as for any change. Never commit to main directly.\n", strings.Join(drafts, ", "), rev)
	} else {
		b.WriteString("2. Every guide exists. Submit only the link changes listed above, as ordinary gated work with `mw add` or `mw goal`.\n")
	}
	example, _ := json.Marshal(guidance)
	fmt.Fprintf(&b, "3. When the work is live, verify with a new run into a new directory: `mw docs plan -out NEW_DIR`. Every guide shows present or kept under another name, and no draft remains.\n4. Opt in to Guidance: set `\"Guidance\": %s` in the project file, adding individual decision files as they appear. AGENTS.md is shared whenever Guidance is set. Then run `mw guidance` to see what main shares and what it omits.\n", example)
	b.WriteString("\n## Related work\n\nThe project guide view, scheduled document maintenance and Daily 10 questions are separate work items. This plan does not change them.\n")
	return b.String()
}
