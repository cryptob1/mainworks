package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

// No command, path, environment, account or transport option on the wire.
type snapshotRequest struct {
	Nonce, Policy, Phase, Script, Revision, Base string
	Worker, Coordinator                          string
	ID, Epoch, Deadline                          int64
}

type snapshotReceipt struct {
	Request snapshotRequest
	Verdict string
	Log     []byte
}

var machineID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var snapshotSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

var localMachineID = func() string {
	b, err := job.ReadRegular("/etc/machine-id", 64)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func snapshotDigest(script string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(script)))
}

func (q snapshotRequest) valid() bool {
	return machineID.MatchString(q.Worker) && machineID.MatchString(q.Coordinator) &&
		q.Worker != q.Coordinator && q.ID > 0 && q.Epoch > 0 && len(q.Nonce) == 26 &&
		(q.Phase == "preflight" || q.Phase == "post-merge") &&
		snapshotSHA.MatchString(q.Revision) && snapshotSHA.MatchString(q.Base) &&
		len(q.Base) == len(q.Revision) && len(q.Policy) == 64 && len(q.Script) == 64 &&
		q.Deadline > time.Now().UnixMilli() && q.Deadline <= time.Now().Add(time.Hour+time.Minute).UnixMilli()
}

// Require one complete canonical frame. In particular a truncated log, a
// missing verdict, duplicate keys or an extra response cannot vote.
func snapshotFrame(v any) []byte {
	b, _ := json.Marshal(v)
	return append(b, '\n')
}

func snapshotDecode(b []byte, v any) bool {
	return json.Unmarshal(b, v) == nil && bytes.Equal(b, snapshotFrame(v))
}

var snapshotTransport = func(ctx context.Context) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/usr/bin/ssh", "-F", "/etc/mainworks/snapshot-ssh.conf",
		"-T", "-a", "-x", "-oBatchMode=yes", "-oClearAllForwardings=yes",
		"-oStrictHostKeyChecking=yes", "-oIdentitiesOnly=yes", "-oConnectTimeout=5",
		"-oServerAliveInterval=5", "-oServerAliveCountMax=2", "--", "mw-snapshot", "snapshot-worker")
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent"}
	return cmd
}

type snapshotOutput struct {
	data bytes.Buffer
}

func (b *snapshotOutput) Write(p []byte) (int, error) {
	if b.data.Len()+len(p) > 100<<10 {
		return 0, errors.New("oversized snapshot receipt")
	}
	return b.data.Write(p)
}

func (p Project) remoteSnapshot(parent context.Context, a ledger.Assignment, r *ledger.Result, phase, script, rev, worker string) error {
	ctx, cancel := context.WithTimeout(parent, time.Duration(p.Seconds)*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	q := snapshotRequest{Nonce: rand.Text(), Policy: p.policyKey(), Phase: phase,
		Script: snapshotDigest(script), Revision: rev, Base: r.Base, ID: a.ID, Epoch: a.Epoch,
		Worker: worker, Coordinator: localMachineID(), Deadline: deadline.UnixMilli()}
	if strings.TrimSpace(script) == "" || !q.valid() || ctx.Err() != nil ||
		phase == "preflight" && (a.Stage != "building" || rev != r.Head || script != p.Preflight) ||
		phase == "post-merge" && (a.Stage != "merged" || rev != a.Candidate || script != p.PostMerge) {
		return errors.New("invalid or unavailable snapshot placement")
	}
	read, write, err := os.Pipe()
	if err != nil {
		return err
	}
	defer read.Close()
	defer write.Close()
	// The remaining open pipe is the worker's disconnect signal.
	if _, err = write.Write(snapshotFrame(q)); err != nil {
		return err
	}
	var out snapshotOutput
	// Persist uncertainty across automatic ledger retries and restarts.
	// The work lock serializes reconciliation with dispatch.
	marker := fmt.Sprintf("%s.mw-snapshot-%d-%s", p.Repo, a.ID, phase)
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("snapshot placement blocked, inspect pending attempt before retry")
	}
	_, err = f.Write(snapshotFrame(q))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	cmd := snapshotTransport(ctx)
	var stderr logBuffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = read, &out, &stderr
	start := time.Now()
	err = job.Run(cmd)
	var reply snapshotReceipt
	if err != nil || ctx.Err() != nil || !q.valid() || !snapshotDecode(out.data.Bytes(), &reply) ||
		reply.Request != q || len(reply.Log) > logLimit {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			r.Detail += fmt.Sprintf("\n%s %s (%s) on trusted snapshot worker %s (stderr)\n%s",
				phase, rev, time.Since(start).Round(time.Millisecond), worker, msg)
		}
		return errors.New("snapshot transport interrupted or receipt invalid, reconcile pending attempt")
	}
	switch reply.Verdict {
	case "passed", "failed", "retry":
	default:
		return errors.New("unknown snapshot verdict, reconcile pending attempt")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err = os.Remove(marker); err != nil {
		return err
	}
	r.Detail += fmt.Sprintf("\n%s %s (%s) on trusted snapshot worker %s\n%s", phase, rev,
		time.Since(start).Round(time.Millisecond), worker, reply.Log)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch reply.Verdict {
	case "passed":
		return nil
	case "failed":
		r.Outcome = "failed"
		return errors.New("snapshot check exited 1")
	default:
		return errors.New("snapshot worker unavailable or check interrupted")
	}
}
