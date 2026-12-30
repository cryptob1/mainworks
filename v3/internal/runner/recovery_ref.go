package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxRefFileBytes   = 2 << 20
	maxRefLines       = 20000
	maxRefEditDist    = 512
	maxRefOps         = 512
	maxRefStoredBytes = 512 << 10
)

// baseRefEdit represents safe edits to a tracked UTF-8 text file whose only
// sensitive-looking bytes are unchanged and inherited verbatim from the exact
// trusted starting tree. Unchanged original lines are referenced only by
// 0-based position and SHA-256 digest; only non-sensitive replacement lines
// are stored.
type baseRefEdit struct {
	Brief      string   `json:"brief"`
	Base       string   `json:"base"`
	Tree       string   `json:"tree"`
	Epoch      int64    `json:"epoch"`
	BlobSHA256 string   `json:"blob_sha256"`
	BaseLines  int      `json:"base_lines"`
	Ops        []lineOp `json:"ops"`
}

// lineOp either references a contiguous slice of original lines [Start, Start+Count)
// verified by SHA-256 digest, or supplies non-sensitive inserted/replacement lines.
type lineOp struct {
	Start  int      `json:"start,omitempty"`
	Count  int      `json:"count,omitempty"`
	Digest string   `json:"digest,omitempty"`
	Lines  []string `json:"lines,omitempty"`
}

type diffStep struct {
	kind byte // '=', '-', '+'
	aIdx int
	bIdx int
}

func isHexOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func isSafeUTF8Text(data []byte) bool {
	return len(data) > 0 && len(data) <= maxRefFileBytes && utf8.Valid(data) && bytes.IndexByte(data, 0) < 0
}

func isValidInsertLine(line string) bool {
	if line == "" || !utf8.ValidString(line) || strings.IndexByte(line, 0) >= 0 {
		return false
	}
	if idx := strings.IndexByte(line, '\n'); idx >= 0 && idx != len(line)-1 {
		return false
	}
	return true
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	var lines []string
	for len(data) > 0 {
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
			lines = append(lines, string(data[:idx+1]))
			data = data[idx+1:]
		} else {
			lines = append(lines, string(data))
			break
		}
	}
	return lines
}

// readTrustedBlob reads a regular file blob directly from immutable Git
// objects at start:name, never from the mutable working tree.
func readTrustedBlob(ctx context.Context, repo, root, start, name string, useRepairObjects bool) ([]byte, error) {
	if !isHexOID(start) {
		return nil, errors.New("invalid trusted tree identity")
	}
	if !filepath.IsLocal(name) || filepath.ToSlash(filepath.Clean(name)) != name || privateName.MatchString(name) {
		return nil, errors.New("invalid trusted blob path")
	}
	git := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "--literal-pathspecs", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"LC_ALL=C",
			"GIT_DIR=" + repo,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_ALLOW_PROTOCOL=file",
		}
		if useRepairObjects {
			cmd.Env = append(cmd.Env, repairObjects(repo, root)...)
		}
		return cmd.Output()
	}
	out, err := git("ls-tree", "-z", "--full-tree", start, "--", name)
	if err != nil {
		return nil, fmt.Errorf("inspecting trusted tree %s: %w", start, err)
	}
	var object string
	for _, entry := range strings.Split(string(out), "\x00") {
		if entry == "" {
			continue
		}
		meta, path, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 || path != name {
			continue
		}
		if (fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" || !isHexOID(fields[2]) {
			return nil, errors.New("trusted path is not a regular blob")
		}
		object = fields[2]
		break
	}
	if object == "" {
		return nil, errors.New("trusted blob not found")
	}
	sizeOut, err := git("cat-file", "-s", object)
	if err != nil {
		return nil, fmt.Errorf("sizing trusted blob %s: %w", object, err)
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(sizeOut)), 10, 64)
	if err != nil || size < 0 || size > maxRefFileBytes {
		return nil, errors.New("trusted blob exceeds size limit")
	}
	data, err := git("cat-file", "blob", object)
	if err != nil {
		return nil, fmt.Errorf("reading trusted blob %s: %w", object, err)
	}
	if int64(len(data)) != size || len(data) > maxRefFileBytes {
		return nil, errors.New("trusted blob size mismatch")
	}
	return data, nil
}

func (c checkpoint) buildBaseRefEdit(ctx context.Context, repo, root, start, name string, workData []byte) (*baseRefEdit, bool) {
	if c.Brief == "" || !isHexOID(c.Base) || !isHexOID(start) {
		return nil, false
	}
	if !isSafeUTF8Text(workData) {
		return nil, false
	}
	baseData, err := readTrustedBlob(ctx, repo, root, start, name, c.Snapshot != "")
	if err != nil || !isSafeUTF8Text(baseData) {
		return nil, false
	}
	baseLines := splitLines(baseData)
	workLines := splitLines(workData)
	if len(baseLines) == 0 || len(baseLines) > maxRefLines || len(workLines) == 0 || len(workLines) > maxRefLines {
		return nil, false
	}
	ops, ok := buildLineOps(baseLines, workLines)
	if !ok || len(ops) == 0 || len(ops) > maxRefOps {
		return nil, false
	}
	ref := &baseRefEdit{
		Brief:      c.Brief,
		Base:       c.Base,
		Tree:       start,
		Epoch:      c.Epoch,
		BlobSHA256: sha256Hex(baseData),
		BaseLines:  len(baseLines),
		Ops:        ops,
	}
	reconstructed, err := reconstructBaseRefEdit(baseData, ref)
	if err != nil || !bytes.Equal(reconstructed, workData) {
		return nil, false
	}
	return ref, true
}

func (c checkpoint) applyBaseRefEdit(ctx context.Context, repo, root, name string, ref *baseRefEdit) ([]byte, error) {
	if ref == nil {
		return nil, errors.New("missing base reference edit")
	}
	if c.Brief == "" || ref.Brief != c.Brief {
		return nil, errors.New("base reference brief mismatch")
	}
	if !isHexOID(c.Base) || ref.Base != c.Base {
		return nil, errors.New("base reference base mismatch")
	}
	start := c.Base
	if c.Snapshot != "" {
		start = c.Snapshot
	}
	if !isHexOID(start) || ref.Tree != start {
		return nil, errors.New("base reference tree mismatch")
	}
	if ref.Epoch != c.Epoch {
		return nil, errors.New("base reference epoch mismatch")
	}
	if c.Binding != nil {
		if c.Binding.Brief != c.Brief || c.Binding.Base != c.Base || c.Binding.Epoch != c.Epoch || c.Binding.RepairTree != c.Snapshot {
			return nil, errors.New("base reference binding mismatch")
		}
	}
	baseData, err := readTrustedBlob(ctx, repo, root, start, name, c.Snapshot != "")
	if err != nil {
		return nil, err
	}
	return reconstructBaseRefEdit(baseData, ref)
}

func reconstructBaseRefEdit(baseData []byte, ref *baseRefEdit) ([]byte, error) {
	if !isSafeUTF8Text(baseData) {
		return nil, errors.New("trusted base blob is not UTF-8 text")
	}
	if !isSHA256Hex(ref.BlobSHA256) || ref.BaseLines <= 0 || ref.BaseLines > maxRefLines {
		return nil, errors.New("invalid base reference metadata")
	}
	if len(ref.Ops) == 0 || len(ref.Ops) > maxRefOps {
		return nil, errors.New("invalid base reference operations")
	}
	if sha256Hex(baseData) != ref.BlobSHA256 {
		return nil, errors.New("trusted base blob digest mismatch")
	}
	baseLines := splitLines(baseData)
	if len(baseLines) != ref.BaseLines {
		return nil, errors.New("trusted base line count mismatch")
	}
	var out bytes.Buffer
	keepSpans := make([][2]int, 0, len(ref.Ops))
	prevEnd := 0
	storedBytes := 0
	outLines := 0
	for _, op := range ref.Ops {
		isKeep := op.Count > 0 || op.Digest != ""
		isInsert := len(op.Lines) > 0
		if isKeep == isInsert {
			return nil, errors.New("invalid base reference operation")
		}
		if isKeep {
			if op.Start < prevEnd || op.Count <= 0 || op.Start+op.Count > len(baseLines) || !isSHA256Hex(op.Digest) {
				return nil, errors.New("invalid base reference line range")
			}
			h := sha256.New()
			startOff := out.Len()
			for i := op.Start; i < op.Start+op.Count; i++ {
				line := baseLines[i]
				if out.Len()+len(line) > maxRefFileBytes {
					return nil, errors.New("reconstructed file exceeds size limit")
				}
				h.Write([]byte(line))
				out.WriteString(line)
			}
			if hex.EncodeToString(h.Sum(nil)) != op.Digest {
				return nil, errors.New("base reference line digest mismatch")
			}
			keepSpans = append(keepSpans, [2]int{startOff, out.Len()})
			prevEnd = op.Start + op.Count
			outLines += op.Count
			if outLines > maxRefLines {
				return nil, errors.New("reconstructed file exceeds line limit")
			}
			continue
		}
		if op.Start != 0 {
			return nil, errors.New("invalid insert operation offset")
		}
		var inserted strings.Builder
		for _, line := range op.Lines {
			if !isValidInsertLine(line) {
				return nil, errors.New("invalid inserted line")
			}
			storedBytes += len(line)
			if storedBytes > maxRefStoredBytes || out.Len()+len(line) > maxRefFileBytes {
				return nil, errors.New("inserted edits exceed size limit")
			}
			if privateData.MatchString(line) {
				return nil, errors.New("sensitive data in inserted line")
			}
			inserted.WriteString(line)
			out.WriteString(line)
			outLines++
			if outLines > maxRefLines {
				return nil, errors.New("reconstructed file exceeds line limit")
			}
		}
		if privateData.MatchString(inserted.String()) {
			return nil, errors.New("sensitive data in inserted block")
		}
	}
	reconstructed := out.Bytes()
	if len(keepSpans) == 0 || !privateMatchesContainedInKeeps(reconstructed, keepSpans) {
		return nil, errors.New("unverified sensitive data in reconstructed file")
	}
	return reconstructed, nil
}

func privateMatchesContainedInKeeps(data []byte, keepSpans [][2]int) bool {
	matches := privateData.FindAllIndex(data, -1)
	if len(matches) == 0 {
		return false
	}
	for _, m := range matches {
		contained := false
		for _, span := range keepSpans {
			if span[0] <= m[0] && m[1] <= span[1] {
				contained = true
				break
			}
		}
		if !contained {
			return false
		}
	}
	return true
}

func buildLineOps(baseLines, workLines []string) ([]lineOp, bool) {
	prefix := 0
	for prefix < len(baseLines) && prefix < len(workLines) && baseLines[prefix] == workLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(baseLines)-prefix && suffix < len(workLines)-prefix &&
		baseLines[len(baseLines)-1-suffix] == workLines[len(workLines)-1-suffix] {
		suffix++
	}
	baseMid := baseLines[prefix : len(baseLines)-suffix]
	workMid := workLines[prefix : len(workLines)-suffix]
	steps, ok := myersDiff(baseMid, workMid, maxRefEditDist)
	if !ok {
		return nil, false
	}
	var ops []lineOp
	addKeep := func(start, count int) {
		if count <= 0 {
			return
		}
		if n := len(ops); n > 0 && ops[n-1].Count > 0 && ops[n-1].Start+ops[n-1].Count == start {
			ops[n-1].Count += count
			return
		}
		ops = append(ops, lineOp{Start: start, Count: count})
	}
	addInsert := func(line string) {
		if n := len(ops); n > 0 && len(ops[n-1].Lines) > 0 {
			ops[n-1].Lines = append(ops[n-1].Lines, line)
			return
		}
		ops = append(ops, lineOp{Lines: []string{line}})
	}
	addKeep(0, prefix)
	for _, s := range steps {
		switch s.kind {
		case '=':
			addKeep(prefix+s.aIdx, 1)
		case '+':
			addInsert(workLines[prefix+s.bIdx])
		}
	}
	addKeep(len(baseLines)-suffix, suffix)
	for i := range ops {
		if ops[i].Count > 0 {
			h := sha256.New()
			for j := ops[i].Start; j < ops[i].Start+ops[i].Count; j++ {
				h.Write([]byte(baseLines[j]))
			}
			ops[i].Digest = hex.EncodeToString(h.Sum(nil))
		}
	}
	return ops, true
}

func myersDiff(a, b []string, maxD int) ([]diffStep, bool) {
	n, m := len(a), len(b)
	if n == 0 {
		if m > maxD {
			return nil, false
		}
		steps := make([]diffStep, m)
		for i := range m {
			steps[i] = diffStep{kind: '+', aIdx: -1, bIdx: i}
		}
		return steps, true
	}
	if m == 0 {
		if n > maxD {
			return nil, false
		}
		steps := make([]diffStep, n)
		for i := range n {
			steps[i] = diffStep{kind: '-', aIdx: i, bIdx: -1}
		}
		return steps, true
	}
	offset := maxD
	v := make([]int, 2*maxD+1)
	trace := make([][]int, 0, 16)
	found := false
	for d := 0; d <= maxD; d++ {
		snap := make([]int, 2*d+1)
		copy(snap, v[offset-d:offset+d+1])
		trace = append(trace, snap)
		for k := -d; k <= d; k += 2 {
			var x int
			if d == 0 {
				x = 0
			} else if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = v[offset+k+1]
			} else {
				x = v[offset+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[offset+k] = x
			if x == n && y == m {
				found = true
				break
			}
		}
		if found {
			break
		}
	}
	if !found {
		return nil, false
	}
	steps := make([]diffStep, 0, n+m)
	x, y := n, m
	for d := len(trace) - 1; d > 0; d-- {
		prev := trace[d]
		k := x - y
		var prevK int
		if k == -d || (k != d && prev[k-1+d] < prev[k+1+d]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := prev[prevK+d]
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			steps = append(steps, diffStep{kind: '=', aIdx: x - 1, bIdx: y - 1})
			x--
			y--
		}
		if x == prevX {
			steps = append(steps, diffStep{kind: '+', aIdx: -1, bIdx: y - 1})
			y--
		} else {
			steps = append(steps, diffStep{kind: '-', aIdx: x - 1, bIdx: -1})
			x--
		}
	}
	for x > 0 && y > 0 {
		steps = append(steps, diffStep{kind: '=', aIdx: x - 1, bIdx: y - 1})
		x--
		y--
	}
	slices.Reverse(steps)
	return steps, true
}
