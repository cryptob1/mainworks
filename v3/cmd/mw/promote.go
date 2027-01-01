package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/promote"
	"mainworks.local/v3/internal/runner"
)

const promoteUsage = "mw promote approve ENVELOPE.json|- | baseline REVISION | run REVISION | status"

const relayUsage = "mw promote-relay keygen NEW_PRIVATE_KEY_FILE | sign PRIVATE_KEY_FILE DECISION.json|-"

// promoteCommand is the supported production promotion CLI. The operator's
// MW_PROMOTION file names the target, owners, pinned relay keys and production
// adapters. Without it, or before the operator sets Enabled, nothing reaches production.
func promoteCommand(ctx context.Context, s *ledger.Store, p runner.Project, in io.Reader, out io.Writer, args []string) error {
	if len(args) == 0 {
		return errors.New(promoteUsage)
	}
	path := os.Getenv("MW_PROMOTION")
	if path == "" {
		return errors.New("production promotion is not configured: set MW_PROMOTION to the operator's promotion file (docs/promotion.md)")
	}
	c, err := promote.LoadConfig(path)
	if err != nil {
		return err
	}
	if filepath.Clean(c.Repo) != filepath.Clean(p.Repo) {
		return errors.New("the promotion file names a different repository than MW_PROJECT; nothing changed")
	}
	r := &promote.Runner{Config: c, Ledger: s, Out: out, Lock: filepath.Clean(p.Repo) + ".mw-production-" + c.Target + ".lock",
		Checkout: func(ctx context.Context, revision, dir string) error {
			return gitops.Checkout(ctx, p.Repo, revision, dir)
		},
		Descends: func(ctx context.Context, older, newer string) (bool, error) {
			return gitops.Ancestor(ctx, p.Repo, older, newer)
		},
	}
	switch {
	case args[0] == "approve" && len(args) == 2:
		data, err := readPromotionDecision(in, args[1])
		if err != nil {
			return err
		}
		d, err := r.Approve(ctx, data, time.Now())
		if err == nil {
			fmt.Fprintf(out, "Recorded the %s decision by %s, relayed by %s (key %s), for %s on %s\n", d.Kind, d.DecidedBy, d.RelayedBy, d.Fingerprint, d.Revision, c.Target)
		}
		return err
	case args[0] == "baseline" && len(args) == 2:
		return r.Baseline(ctx, args[1])
	case args[0] == "run" && len(args) == 2:
		return r.Run(ctx, args[1])
	case args[0] == "status" && len(args) == 1:
		st, err := r.Status(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(st)
	}
	return errors.New(promoteUsage)
}

// promoteRelay runs on the authorized relay's own host. It opens no project,
// database or network. The private key stays in a 0600 file named by path:
// it never appears in argv, the environment or the output.
func promoteRelay(in io.Reader, out io.Writer, args []string) error {
	switch {
	case len(args) == 2 && args[0] == "keygen":
		pub, fingerprint, err := promote.GenerateRelayKey(args[1])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "PublicKey %s\nFingerprint %s\n", pub, fingerprint)
		return err
	case len(args) == 3 && args[0] == "sign":
		data, err := readPromotionDecision(in, args[2])
		if err != nil {
			return err
		}
		envelope, err := promote.SignFile(args[1], data)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s\n", envelope)
		return err
	}
	return errors.New(relayUsage)
}

func readPromotionDecision(in io.Reader, path string) ([]byte, error) {
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		in = f
	}
	data, err := io.ReadAll(io.LimitReader(in, 65537))
	if err == nil && len(data) > 65536 {
		err = errors.New("decision larger than 64 KiB")
	}
	return data, err
}
