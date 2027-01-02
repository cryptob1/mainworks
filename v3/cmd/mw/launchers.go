package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mainworks.local/v3/internal/launcher"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

const launchersUsage = "mw release-launchers | mw release-launchers apply | mw release-launchers rollback, with MW_PROJECT set to the bound project"

// previousFile suffix for the private rollback record written beside the
// switched project file. It records the exact Builder and Review commands
// the project ran before the switch, so mw release-launchers rollback can
// restore them through the same validated policy swap.
const previousSuffix = ".previous-launchers.json"

type previousCommands struct {
	Builder string    `json:"builder"`
	Review  string    `json:"review"`
	At      time.Time `json:"at"`
}

// launcherDir is the engine directory the doctor and the switch inspect;
// a variable so tests can point it at a fixture copy of the release.
var launcherDir = launcher.EngineDir

// releaseLaunchers previews, applies or rolls back the move of a bound
// project onto the launchers the running engine releases. The preview is
// read-only and opens no database. The apply and the rollback are one
// transactional policy change through ledger.Store.ExtendLaunchers, with
// the previous commands recorded beside the switched project file for
// rollback. See docs/operations.md and docs/upgrade.md.
func releaseLaunchers(args []string) error {
	sub := "preview"
	if len(args) == 1 {
		sub = args[0]
	} else if len(args) != 0 {
		return errors.New(launchersUsage)
	}
	switch sub {
	case "preview", "apply", "rollback":
	default:
		return errors.New(launchersUsage)
	}
	boundPath := os.Getenv("MW_PROJECT")
	if boundPath == "" {
		return errors.New("set MW_PROJECT to the bound project")
	}
	if sub == "rollback" {
		return releaseLaunchersRollback(boundPath)
	}
	p, _, err := runner.Load(boundPath)
	if err != nil {
		return err
	}
	dir := launcherDir()
	findings := launcher.Findings(p.Builder, p.Review, dir)
	if len(findings) == 0 {
		fmt.Println("The Builder and Code Reviewer commands already run the launchers this engine releases; there is nothing to switch. A statement appears in mw doctor only when a configured command is not the released launcher.")
		return nil
	}
	// The switch rewrites only commands that name a launcher copy; a custom
	// wrapper has no token to retarget and is left in place with the
	// supported alternative named. A forked role is still switched when its
	// counterpart is a custom wrapper.
	roles := []struct{ key, role, command string }{
		{"Builder", "Builder", p.Builder},
		{"Review", "Code Reviewer", p.Review},
	}
	switchable := map[string]bool{}
	for _, rc := range roles {
		for _, f := range findings {
			if f.Role == rc.role {
				switchable[rc.key] = f.Switchable()
			}
		}
	}
	if len(switchable) == 0 || !switchable["Builder"] && !switchable["Review"] {
		f := findings[0]
		return fmt.Errorf("no configured command names a launcher copy to retarget; the %s command must point at this engine's released launcher (%s); carry private prompt additions through the documented %s file beside it, not through a fork", f.Role, f.Released, launcher.ExtraFileName)
	}
	if sub == "preview" {
		fmt.Println("The doctor findings for this project, and the exact switch preview:")
		for _, f := range findings {
			fmt.Printf("%s: %s\n", f.Role, f.Summary())
		}
		for _, rc := range roles {
			if !switchable[rc.key] {
				continue
			}
			next, changed, err := launcher.Retarget(rc.command, dir)
			if err != nil {
				return err
			}
			if changed {
				fmt.Printf("%s command would become:\n  %s\n", rc.role, next)
			}
		}
		fmt.Println("The switch is one transactional policy change and records the previous commands beside the new project file for rollback. Run mw release-launchers apply while the project is paused and drained.")
		return nil
	}
	// Apply. The proposed file is generated beside the bound file so the
	// operator only repoints MW_PROJECT afterwards.
	nextPath := strings.TrimSuffix(boundPath, ".json") + "-released.json"
	if nextPath == boundPath {
		nextPath = boundPath + "-released.json"
	}
	data, err := os.ReadFile(boundPath)
	if err != nil {
		return err
	}
	var raw map[string]any
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	if err = dec.Decode(&raw); err != nil {
		return err
	}
	changedAny := false
	for _, rc := range roles {
		if !switchable[rc.key] {
			continue
		}
		next, changed, err := launcher.Retarget(rc.command, dir)
		if err != nil {
			return err
		}
		if changed {
			raw[rc.key] = next
			changedAny = true
		}
	}
	if !changedAny {
		return errors.New("no configured command could be retargeted onto the released launchers")
	}
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(nextPath, append(out, '\n'), 0600); err != nil {
		return err
	}
	// Record the previous commands for rollback before the ledger swap, so
	// a switch is always reversible even if a later step fails.
	prev := previousCommands{Builder: p.Builder, Review: p.Review, At: time.Now().UTC()}
	pb, err := json.MarshalIndent(prev, "", "  ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(nextPath+previousSuffix, append(pb, '\n'), 0600); err != nil {
		return err
	}
	repo, from, to, err := runner.LauncherExtension(boundPath, nextPath)
	if err != nil {
		return err
	}
	db := os.Getenv("MW_DATABASE_URL")
	if db == "" {
		return errors.New("set MW_DATABASE_URL")
	}
	ctx := context.Background()
	s, err := ledger.Open(ctx, db, from)
	if err != nil {
		return err
	}
	defer s.Close()
	if err = s.ExtendLaunchers(ctx, repo, from, to); err != nil {
		return err
	}
	fmt.Printf("Switched the Builder and Code Reviewer commands to the launchers this engine releases. Before restarting, point MW_PROJECT at %s for every mw process, then restart the Coordinator, dashboard and operator CLI. The project stays paused; run mw resume only when you are ready for the queue to claim work again. The previous commands are recorded in %s; mw release-launchers rollback restores them through the same transactional policy change. The extra-instructions file %s beside the released launcher carries private prompt additions, so no fork is needed.\n", nextPath, nextPath+previousSuffix, launcher.ExtraFileName)
	return nil
}

// releaseLaunchersRollback restores the recorded previous Builder and
// Review commands through the same validated, transactional policy swap.
func releaseLaunchersRollback(boundPath string) error {
	pb, err := os.ReadFile(boundPath + previousSuffix)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("no recorded previous commands beside %s; only a project switched by this engine records them", boundPath)
		}
		return err
	}
	var prev previousCommands
	if err = json.Unmarshal(pb, &prev); err != nil {
		return fmt.Errorf("the recorded previous commands beside %s are unusable: %w", boundPath, err)
	}
	data, err := os.ReadFile(boundPath)
	if err != nil {
		return err
	}
	var raw map[string]any
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	if err = dec.Decode(&raw); err != nil {
		return err
	}
	raw["Builder"], raw["Review"] = prev.Builder, prev.Review
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	nextPath := filepath.Join(filepath.Dir(boundPath), strings.TrimSuffix(filepath.Base(boundPath), ".json")+"-rollback.json")
	if err = os.WriteFile(nextPath, append(out, '\n'), 0600); err != nil {
		return err
	}
	repo, from, to, err := runner.LauncherExtension(boundPath, nextPath)
	if err != nil {
		return err
	}
	db := os.Getenv("MW_DATABASE_URL")
	if db == "" {
		return errors.New("set MW_DATABASE_URL")
	}
	ctx := context.Background()
	s, err := ledger.Open(ctx, db, from)
	if err != nil {
		return err
	}
	defer s.Close()
	if err = s.ExtendLaunchers(ctx, repo, from, to); err != nil {
		return err
	}
	if err = os.Remove(boundPath + previousSuffix); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fmt.Printf("Restored the previous Builder and Code Reviewer commands. Before restarting, point MW_PROJECT at %s for every mw process, then restart the Coordinator, dashboard and operator CLI. The project stays paused; run mw resume only when you are ready for the queue to claim work again.\n", nextPath)
	return nil
}
