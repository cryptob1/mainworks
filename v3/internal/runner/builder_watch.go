package runner

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// Only explicitly local, non-escaping adapters may use this. A fresh PID,
// a missing heartbeat or a lost network connection is not proof of death.
// On Linux a service cgroup cannot be removed with live members. A new
// inode at that same path, or a new boot on this host, fences its old tree.
func localGeneration() (string, string, error) {
	read := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(data))
	}
	machine := read("/etc/machine-id")
	boot := read("/proc/sys/kernel/random/boot_id")
	group, ok := strings.CutPrefix(read("/proc/self/cgroup"), "0::/")
	if !ok || !filepath.IsLocal(group) || !strings.HasSuffix(group, ".service") || strings.Contains(group, "\n") || len(machine) != 32 || len(boot) != 36 {
		return "", "", errors.New("local Builder recovery needs a dedicated cgroup v2 service and host identity")
	}
	var st syscall.Stat_t
	if err := syscall.Stat(filepath.Join("/sys/fs/cgroup", group), &st); err != nil {
		return "", "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(machine+"\x00"+group))), fmt.Sprintf("%s/%d", boot, st.Ino), nil
}

var (
	localIdentity               = localGeneration
	builderRenewEvery           = 20 * time.Second
	builderWatchLog   io.Writer = os.Stderr
)

func (p Project) localBuilder(account string) bool {
	return p.BuilderSnapshots && account != "" && slices.Contains(p.LocalBuilderAccounts, account)
}

func (p Project) watchBuilder(ctx context.Context, s *ledger.Store, a ledger.Assignment) (func(), error) {
	if a.Stage != "building" || !p.localBuilder(a.Account) {
		return nil, nil
	}
	host, gen, err := localIdentity()
	if err != nil {
		return nil, err
	}
	first, end := context.WithTimeout(ctx, 5*time.Second)
	err = s.RenewBuilder(first, a, host, gen)
	end()
	if err != nil {
		return nil, errors.New("local Builder lease unavailable before launch")
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(builderRenewEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			req, stop := context.WithTimeout(ctx, 5*time.Second)
			err := s.RenewBuilder(req, a, host, gen)
			stop()
			if errors.Is(err, ledger.ErrStale) {
				return
			}
			if err != nil && ctx.Err() == nil {
				fmt.Fprintf(builderWatchLog, "Builder %d heartbeat unavailable, keeping hard deadline\n", a.ID)
			}

		}
	}()
	return func() { cancel(); <-done }, nil
}

func (p Project) ReapLocalBuilders(ctx context.Context, s *ledger.Store) error {
	host, gen, err := localIdentity()
	if err != nil {
		return err
	}
	jobs, err := s.SilentBuilders(ctx, host)
	if err != nil {
		return err
	}
	for _, b := range jobs {
		if !p.localBuilder(b.Account) || b.Generation == gen || b.Generation == "" {
			fmt.Fprintf(builderWatchLog, "Builder %d: worker stop unconfirmed, keeping hard deadline\n", b.ID)
			continue
		}
		lock, err := p.lockWork(b.ID)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			fmt.Fprintf(builderWatchLog, "Builder %d: work lock still held, keeping hard deadline\n", b.ID)
			continue
		}
		if err != nil {
			return err
		}
		err = s.ExpireStoppedBuilder(ctx, b)
		lock.Close()
		if err != nil && !errors.Is(err, ledger.ErrStale) {
			return err
		}
	}
	return nil
}
