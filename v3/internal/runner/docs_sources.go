package runner

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"

	"mainworks.local/v3/internal/gitops"
)

var standardDocs = []string{"AGENTS.md", "docs/product.md", "docs/architecture.md", "docs/workflows.md", "docs/invariants.md"}
var docsSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
var sourceToken = regexp.MustCompile("[A-Za-z0-9_@.-]+(/[A-Za-z0-9_@.-]+)+/?|[A-Za-z0-9_-]+\\.[A-Za-z0-9_]+")
var errDocsLimit = errors.New("guide audit exceeds its input limit")

type docsMap struct {
	GuideSources map[string][]string
	FeatureMap   []struct {
		Paths []string
		Flows []struct {
			Paths []string
			Tests []struct{ Path string }
		}
	}
	ProductArchitecture []struct{ Paths []string }
}

func docsLocal(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.HasPrefix(name, "../") &&
		!path.IsAbs(name) && path.Clean(name) == name && len(name) <= 512 && !strings.ContainsAny(name, "\\\x00\r\n\t")
}

func (m docsMap) mappings() (map[string][]string, error) {
	out := map[string][]string{}
	for name, refs := range m.GuideSources {
		if !docsLocal(name) {
			return nil, errors.New("invalid guide mapping")
		}
		out[name] = slices.Clone(refs)
	}
	for _, feature := range m.FeatureMap {
		out["docs/product.md"] = append(out["docs/product.md"], feature.Paths...)
		for _, flow := range feature.Flows {
			refs := slices.Clone(flow.Paths)
			for _, test := range flow.Tests {
				refs = append(refs, test.Path)
			}
			for _, name := range []string{"docs/product.md", "docs/workflows.md"} {
				out[name] = append(out[name], refs...)
			}
		}
	}
	for _, component := range m.ProductArchitecture {
		out["docs/architecture.md"] = append(out["docs/architecture.md"], component.Paths...)
	}
	for _, refs := range out {
		if len(refs) > 1024 {
			return nil, errDocsLimit
		}
		for _, ref := range refs {
			if !docsLocal(strings.TrimSuffix(ref, "/")) {
				return nil, errors.New("invalid guide source")
			}
		}
	}
	return out, nil
}

// Bound output before allocation, including names from hostile Git trees.
func (p Project) docsGit(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "--git-dir=" + p.Repo, "--literal-pathspecs"}, args...)...)
	cmd.Env = []string{"LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL="}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err = cmd.Start(); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(pipe, 2<<20+1))
	if len(data) > 2<<20 || err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", errDocsLimit
	}
	return string(data), cmd.Wait()
}

type docsChange struct {
	commit string
	paths  []string
}

// Follow landed first-parent changes, including both sides of a rename.
// An incomplete interval invalidates any previous clean assessment.
func (p Project) docsChanges(ctx context.Context, old, tip string) ([]docsChange, bool, error) {
	if old == tip {
		return nil, false, nil
	}
	log, err := p.docsGit(ctx, "rev-list", "--first-parent", "--max-count=33", tip)
	if err != nil {
		return nil, false, err
	}
	ids := strings.Fields(log)
	var changes []docsChange
	total := 0
	for i, id := range ids {
		if id == old {
			return changes, false, nil
		}
		if i == 32 {
			return changes, true, nil
		}
		args := []string{"diff-tree", "-r", "--no-renames", "--no-commit-id", "--name-only", "-z"}
		if i+1 < len(ids) {
			args = append(args, ids[i+1], id)
		} else {
			args = append(args, "--root", id)
		}
		out, err := p.docsGit(ctx, args...)
		if err != nil {
			return nil, false, err
		}
		total += len(out)
		if total > 4<<20 {
			return changes, true, nil
		}
		changes = append(changes, docsChange{id, strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")})
	}
	return changes, old != "", nil
}

func (p Project) docsRefs(ctx context.Context, tip, name string, mapped []string) ([]string, error) {
	data, err := gitops.Blob(ctx, p.Repo, tip, name, guideFileLimit)
	if err != nil {
		return nil, err
	}
	refs := slices.Clone(mapped)
	for _, token := range sourceToken.FindAllString(string(data), 2049) {
		ref := strings.TrimSuffix(strings.TrimPrefix(token, "./"), ".")
		if docsLocal(strings.TrimSuffix(ref, "/")) && ref != name {
			refs = append(refs, ref)
		}
	}
	if len(refs) > 2048 {
		return nil, errDocsLimit
	}
	slices.Sort(refs)
	return slices.Compact(refs), nil
}

func docsTouches(refs []string, file string) bool {
	if file == "" {
		return false
	}
	for name := file; name != "." && name != "/"; name = path.Dir(name) {
		if _, ok := slices.BinarySearch(refs, name); ok {
			return true
		}
		if _, ok := slices.BinarySearch(refs, name+"/"); ok {
			return true
		}
	}
	return false
}
