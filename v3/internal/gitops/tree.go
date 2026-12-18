package gitops

import (
	"context"
	"slices"
	"strings"
)

// TreeModes reads the committed tree of rev without a checkout. It returns
// the Git mode of each requested path that exists, such as 100644 for a
// regular file or 040000 for a directory. Paths are literal, never patterns.
// Nothing is executed. -t keeps tree entries that a plain ls-tree would hide
// when a directory and its children are requested in the same call.
// The default -z format prints raw paths after a TAB. A custom --format
// would C-quote names containing quotes or non-ASCII bytes, so those files
// would wrongly read as missing.
func TreeModes(ctx context.Context, repo, rev string, paths []string) (map[string]string, error) {
	if err := bare(ctx, repo); err != nil {
		return nil, err
	}
	if err := commit(ctx, repo, rev); err != nil {
		return nil, err
	}
	modes := map[string]string{}
	if len(paths) == 0 {
		return modes, nil
	}
	args := append([]string{"--git-dir=.", "--literal-pathspecs", "ls-tree", "-t", "-z", "--full-tree", rev, "--"}, paths...)
	out, err := git(ctx, repo, args...)
	if err != nil {
		return nil, err
	}
	// Each entry is "MODE SP TYPE SP OBJECT TAB PATH" with the raw path.
	for _, entry := range strings.Split(out, "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if ok && len(fields) == 3 && slices.Contains(paths, name) {
			modes[name] = fields[0]
		}
	}
	return modes, nil
}
