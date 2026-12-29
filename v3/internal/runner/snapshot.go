package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// A native Builder that edits a disposable copy outside the checkout leaves
// the checkout clean, so an interrupted attempt would otherwise save nothing.
// With BuilderSnapshots the Coordinator binds an export directory beside the
// checkout to one assignment, and a trusted adapter such as
// scripts/scratch-snapshot replaces snapshot.json there atomically. Capture
// uses the snapshot only when the checkout itself holds no edits, filters it
// again with the same privacy rules and limit, checks every hash and the
// whole binding, and keeps the result in the checkpoint before deleting the
// export, so it restores once. A snapshot never approves, tests or credits.

// scratchLimit matches the 32 MiB checkpoint limit for working files.
const scratchLimit = 32 << 20

// Fixed notes. They state counts only, never paths or contents.
const (
	scratchUnreadable = "Scratch snapshot ignored: incomplete or unreadable"
	scratchStale      = "Scratch snapshot ignored: written for another assignment"
	scratchOversized  = "Scratch snapshot ignored: larger than the snapshot limit"
	scratchCorrupt    = "Scratch snapshot ignored: a file failed its hash check"
)

// scratchBinding names exactly one Builder assignment.
type scratchBinding struct {
	Project    string `json:"project"`
	Work       int64  `json:"work"`
	Brief      string `json:"brief"`
	Base       string `json:"base"`
	RepairTree string `json:"repair_tree,omitempty"`
	Previous   string `json:"previous"`
	Epoch      int64  `json:"epoch"`
}

type scratchFile struct {
	Name       string `json:"name"`
	Executable bool   `json:"executable,omitempty"`
	Deleted    bool   `json:"deleted,omitempty"`
	Data       []byte `json:"data,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
}

type scratchExport struct {
	Version  int            `json:"version"`
	Binding  scratchBinding `json:"binding"`
	Complete bool           `json:"complete"`
	Files    []scratchFile  `json:"files"`
	Omitted  int            `json:"omitted"`
}

func scratchDir(root string) string { return filepath.Join(root, "export") }

// writeScratchBinding replaces the export directory with a fresh binding, so
// no snapshot from an earlier assignment or a late writer survives it.
func writeScratchBinding(root string, b scratchBinding) error {
	dir := scratchDir(root)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".binding.tmp")
	if err = os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "binding.json"))
}

// readScratchExport returns the edits of the latest complete snapshot bound
// to b, or nil with a fixed note when it is missing, stale, partial, corrupt
// or larger than limit.
func readScratchExport(root string, b scratchBinding, limit int64) ([]edit, string) {
	f, err := os.OpenFile(filepath.Join(scratchDir(root), "snapshot.json"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ""
	}
	if err != nil {
		return nil, scratchUnreadable
	}
	defer f.Close()
	ceiling := 2*limit + 1<<20
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, scratchUnreadable
	}
	if info.Size() > ceiling {
		return nil, scratchOversized
	}
	data, err := io.ReadAll(io.LimitReader(f, ceiling+1))
	if err != nil {
		return nil, scratchUnreadable
	}
	if int64(len(data)) > ceiling {
		return nil, scratchOversized
	}
	var s scratchExport
	if json.Unmarshal(data, &s) != nil || s.Version != 1 || !s.Complete {
		return nil, scratchUnreadable
	}
	if s.Binding != b {
		return nil, scratchStale
	}
	edits := make([]edit, 0)
	omitted, total := max(s.Omitted, 0), int64(0)
	seen := map[string]bool{}
	for _, file := range s.Files {
		name := file.Name
		if name == "" || seen[name] || !filepath.IsLocal(name) || filepath.ToSlash(filepath.Clean(name)) != name || privateName.MatchString(name) {
			omitted++
			continue
		}
		seen[name] = true
		if file.Deleted {
			edits = append(edits, edit{Name: name})
			continue
		}
		sum := sha256.Sum256(file.Data)
		if hex.EncodeToString(sum[:]) != file.SHA256 {
			return nil, scratchCorrupt
		}
		if total += int64(len(file.Data)); total > limit {
			return nil, scratchOversized
		}
		if privateData.Match(file.Data) {
			omitted++
			continue
		}
		mode := os.FileMode(0600)
		if file.Executable {
			mode |= 0100
		}
		edits = append(edits, edit{Name: name, Mode: mode, Data: file.Data})
	}
	return edits, fmt.Sprintf("Restored %d scratch snapshot files, %d omitted for privacy or limits", len(edits), omitted)
}
