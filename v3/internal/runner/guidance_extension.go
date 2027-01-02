package runner

import (
	"errors"
	"fmt"
	"os"
	"slices"
)

// GuidanceExtension accepts only appending the core project document paths
// (AGENTS.md, the resolved Product document, docs/DESIGN.md and
// docs/SECURITY.md) to the end of Guidance. Removing the appended suffix
// must reproduce the bound policy key exactly, so reviewers, proofs, limits
// and commands stay the same. The command never reorders, removes or
// replaces an entry. Guidance is project policy, so the operator reviews
// the change on the Product guide page and in `mw docs` before running
// extend-docs.
//
// Both projects are loaded the way the running coordinator does, with
// LoadView, so the transactional accept works for every project the
// coordinator accepts. A legacy isolated project needs independent approval
// of both complete policies: the bound one under MW_LEGACY_ISOLATED_POLICY
// and the new one under MW_LEGACY_ISOLATED_NEXT_POLICY, like the other
// legacy extend commands.
// coreDocPaths are the only paths extend-docs may append to Guidance:
// the core document names docsync checks, including the Product
// alternates. A proposal is a proposal: the operator accepts adding
// exactly those paths, nothing else.
var coreDocPaths = []string{
	"AGENTS.md", "docs/product.md", "docs/PRODUCT.md", "PRODUCT.md",
	"docs/DESIGN.md", "docs/SECURITY.md",
}

func GuidanceExtension(boundPath, nextPath string) (Project, string, string, []string, error) {
	boundApproved := os.Getenv("MW_LEGACY_ISOLATED_POLICY")
	nextApproved := os.Getenv("MW_LEGACY_ISOLATED_NEXT_POLICY")
	if (boundApproved == "") != (nextApproved == "") {
		return Project{}, "", "", nil, errors.New("legacy extend-docs requires both MW_LEGACY_ISOLATED_POLICY and MW_LEGACY_ISOLATED_NEXT_POLICY")
	}
	var projects [2]Project
	var keys [2]string
	for i, path := range []string{boundPath, nextPath} {
		data, err := os.ReadFile(path)
		if err != nil {
			return Project{}, "", "", nil, err
		}
		approved := boundApproved
		if i == 1 {
			approved = nextApproved
		}
		projects[i], keys[i], err = decodeProject(data, approved)
		if err != nil {
			return Project{}, "", "", nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	bound, key, next, nextKey := projects[0], keys[0], projects[1], keys[1]
	if boundApproved != "" && boundApproved == nextApproved {
		return Project{}, "", "", nil, errors.New("legacy extend-docs requires a separately approved new policy")
	}
	n := len(bound.Guidance)
	if len(next.Guidance) <= n {
		return Project{}, "", "", nil, errors.New("append at least one core document path to the end of Guidance")
	}
	added := slices.Clone(next.Guidance[n:])
	trimmed := next
	trimmed.Guidance = next.Guidance[:n]
	if trimmed.policyKey() != key {
		return Project{}, "", "", nil, errors.New("the new project changes more than appending Guidance paths")
	}
	for _, path := range added {
		if !slices.Contains(coreDocPaths, path) {
			return Project{}, "", "", nil, fmt.Errorf("%s is not a core project document path", path)
		}
		if slices.Contains(bound.Guidance, path) {
			return Project{}, "", "", nil, fmt.Errorf("%s is already in Guidance", path)
		}
	}
	return next, key, nextKey, added, nil
}
