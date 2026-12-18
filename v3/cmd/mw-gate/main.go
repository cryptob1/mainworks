// mw-gate runs Mainworks V2's local preMerge checks in a trusted V3
// TestRunner checkout. It never takes the command list from the proposal.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

type selection struct {
	Command, Pattern, Durations string
}
type check struct {
	Check, Command, Source, Reason string
	Paths                          []string
	Selection                      *selection
}

func main() {
	if err := runSuites(os.Getenv("MW_BASE"), os.Getenv("MW_REVISION"), os.Getenv("MW_PROOFS"),
		os.Getenv("MW_REQUIRED_SUITES"), os.Getenv("MW_SUITE_RESULTS"), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		var failure *failed
		if errors.As(err, &failure) {
			os.Exit(1)
		}
		os.Exit(75)
	}
}

// Only a check command's explicit exit 1 is a verdict. A missing tool,
// selector failure or unsupported policy cannot attest to the candidate.
type failed struct{ error }

func git(args ...string) (string, error) {
	data, err := exec.Command("git", args...).Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(data), nil
}

func clean(revision string) error {
	head, err := git("rev-parse", "--verify", "HEAD")
	if err != nil || strings.TrimSpace(head) != revision {
		return errors.New("HEAD differs from MW_REVISION")
	}
	_, err = git("diff", "--quiet", "--no-ext-diff", revision, "--")
	if err != nil {
		return errors.New("tracked files differ from MW_REVISION")
	}
	return nil
}

// Restrict this adapter to direct argv commands. Quoting, service setup
// and other runners need explicit support, never a silent shell fallback.
var plain = regexp.MustCompile(`^[a-zA-Z0-9_./:=,@+ -]+$`)

func command(text string, args []string) (*exec.Cmd, error) {
	argv := strings.Fields(text)
	if len(argv) == 0 || !plain.MatchString(text) {
		return nil, fmt.Errorf("expected a direct command, got %q", text)
	}
	return exec.Command(argv[0], append(argv[1:], args...)...), nil
}

func plan(base, proofs string, required, paths []string, log io.Writer) ([]check, error) {
	policy, err := git("show", base+":mainworks.json")
	if err != nil {
		return nil, errors.New("cannot read mainworks.json on MW_BASE")
	}
	var config struct {
		Delivery struct {
			MergeGate struct{ PreMerge json.RawMessage }
		}
	}
	if err = json.Unmarshal([]byte(policy), &config); err != nil {
		return nil, err
	}
	var declared []check
	decoder := json.NewDecoder(bytes.NewReader(config.Delivery.MergeGate.PreMerge))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&declared); err != nil {
		return nil, fmt.Errorf("unsupported preMerge contract: %w", err)
	}
	var names []string
	if proofs != "" {
		if err = json.Unmarshal([]byte(proofs), &names); err != nil {
			return nil, fmt.Errorf("MW_PROOFS: %w", err)
		}
	}
	forced := map[string]bool{}
	for _, name := range names {
		if key, ok := strings.CutPrefix(name, "check:"); ok {
			forced[key] = true
		}
	}
	// Suite IDs the operator declared for a journey are check names.
	for _, name := range required {
		forced[name] = true
	}
	seen := map[string]bool{}
	var selected []check
	for _, c := range declared {
		if strings.TrimSpace(c.Check) == "" || seen[c.Check] {
			return nil, fmt.Errorf("empty or duplicate check %q", c.Check)
		}
		seen[c.Check] = true
		if _, err := command(c.Command, nil); err != nil {
			return nil, fmt.Errorf("check %s: %w", c.Check, err)
		}
		needed := c.Paths == nil || forced[c.Check]
		for _, prefix := range c.Paths {
			for _, path := range paths {
				if prefix == path || strings.HasSuffix(prefix, "/") && strings.HasPrefix(path, prefix) {
					needed = true
				}
			}
		}
		if needed {
			selected = append(selected, c)
		} else {
			fmt.Fprintf(log, "SKIP %s (no matching path)\n", c.Check)
		}
	}
	for name := range forced {
		if !seen[name] {
			return nil, fmt.Errorf("required check %q is undeclared", name)
		}
	}
	if len(selected) == 0 {
		return nil, errors.New("no applicable preMerge checks")
	}
	return selected, nil
}

func selectTests(s selection, base, revision string, paths []string) ([]string, error) {
	pattern, err := regexp.Compile(s.Pattern)
	if err != nil || s.Pattern == "" {
		return nil, errors.New("invalid selection pattern")
	}
	cmd, err := command(s.Command, paths)
	if err != nil {
		return nil, err
	}
	cmd.Env = append(os.Environ(), "MAINWORKS_SELECTION_BASE="+base)
	output, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("selector failed: %w: %.2048s", err, exit.Stderr)
		}
		return nil, fmt.Errorf("selector failed: %w", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	mode, _, ok := strings.Cut(lines[0], ": ")
	if !ok || mode != "affected" && mode != "full" {
		return nil, errors.New("expected affected or full selection")
	}
	tree, err := git("ls-tree", "-r", "--name-only", "-z", revision)
	if err != nil {
		return nil, err
	}
	tracked := map[string]bool{}
	var all []string
	for _, file := range strings.Split(tree, "\x00") {
		if file != "" && !strings.HasPrefix(file, "-") && pattern.MatchString(file) {
			all = append(all, file)
			tracked[file] = true
		}
	}
	if len(all) == 0 {
		return nil, errors.New("no committed tests match selection pattern")
	}
	for _, file := range lines[1:] {
		if !tracked[file] {
			return nil, fmt.Errorf("invalid or repeated selected test %q", file)
		}
		delete(tracked, file)
	}
	// The V2 selector can return zero files for docs. Pay for a full run
	// instead of treating an unexecuted check as a pass in this pilot.
	if mode == "full" || len(lines) == 1 {
		return all, nil
	}
	return lines[1:], nil
}

func run(base, revision, proofs string, log io.Writer) error {
	return runSuites(base, revision, proofs, "", "", log)
}

// suiteResult is one entry of the MW_SUITE_RESULTS receipt. Cases counts the
// selected test files of a selection check and one for a plain command.
type suiteResult struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Cases  int    `json:"cases"`
}

func runSuites(base, revision, proofs, suites, results string, log io.Writer) error {
	sha := regexp.MustCompile(`^[a-f0-9]{40}([a-f0-9]{24})?$`)
	if !sha.MatchString(base) || !sha.MatchString(revision) {
		return errors.New("MW_BASE and MW_REVISION must be full commit IDs")
	}
	var required []string
	if (suites != "" && json.Unmarshal([]byte(suites), &required) != nil) || (suites == "") != (results == "") {
		return errors.New("MW_REQUIRED_SUITES must be a JSON array of suite IDs given with MW_SUITE_RESULTS")
	}
	if err := clean(revision); err != nil {
		return err
	}
	if _, err := git("merge-base", "--is-ancestor", base, revision); err != nil {
		return errors.New("MW_REVISION must include MW_BASE")
	}
	diff, err := git("diff", "--no-renames", "--name-only", "-z", base, revision, "--")
	if err != nil {
		return err
	}
	var paths []string
	if diff != "" {
		paths = strings.Split(strings.TrimSuffix(diff, "\x00"), "\x00")
	}
	fmt.Fprintf(log, "preMerge base=%s candidate=%s changed=%d\n", base, revision, len(paths))
	checks, err := plan(base, proofs, required, paths, log)
	if err != nil {
		return err
	}
	var executed []suiteResult
	for _, c := range checks {
		var files []string
		if c.Selection != nil {
			files, err = selectTests(*c.Selection, base, revision, paths)
			if err != nil {
				return fmt.Errorf("%s: %w", c.Check, err)
			}
			if err = clean(revision); err != nil {
				return err
			}
		}
		cmd, err := command(c.Command, files)
		if err != nil {
			return err
		}
		fmt.Fprintf(log, "RUN %s · %s", c.Check, c.Command)
		if files != nil {
			fmt.Fprintf(log, " · selected=%d", len(files))
			for _, file := range files[:min(len(files), 12)] {
				fmt.Fprintf(log, " %q", file)
			}
			if len(files) > 12 {
				fmt.Fprint(log, " …")
			}
		}
		fmt.Fprintln(log)
		// Keep verbose passing suites from displacing the coverage summary
		// in the bounded report that the Code Reviewer receives.
		output := &tail{}
		cmd.Stdout, cmd.Stderr = output, output
		if err = cmd.Run(); err != nil {
			fmt.Fprintln(log, string(output.data))
			if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1 {
				return &failed{fmt.Errorf("FAIL %s", c.Check)}
			}
			return fmt.Errorf("%s: %w", c.Check, err)
		}
		if err = clean(revision); err != nil {
			return err
		}
		fmt.Fprintln(log, "PASS", c.Check)
		cases := 1
		if c.Selection != nil {
			cases = len(files)
		}
		executed = append(executed, suiteResult{c.Check, "passed", cases})
	}
	if results != "" {
		if err = writeResults(results, revision, executed); err != nil {
			return fmt.Errorf("MW_SUITE_RESULTS: %w", err)
		}
	}
	fmt.Fprintf(log, "preMerge passed=%d\n", len(checks))
	return nil
}

func writeResults(path, revision string, suites []suiteResult) error {
	data, err := json.Marshal(struct {
		Revision string        `json:"revision"`
		Suites   []suiteResult `json:"suites"`
	}{revision, suites})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

type tail struct{ data []byte }

func (b *tail) Write(p []byte) (int, error) {
	b.data = append(b.data, p...)
	if len(b.data) > 8192 {
		b.data = b.data[len(b.data)-8192:]
	}
	return len(p), nil
}
