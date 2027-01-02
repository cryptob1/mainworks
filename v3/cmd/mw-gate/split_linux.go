//go:build linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	splitDrainTimeout = 5 * time.Second
	splitDrainPoll    = 5 * time.Millisecond
)

// runSplitWorker starts a split lane worker in its own session (so SID == PGID
// == worker PID) with a graceful SIGTERM stop before escalating to SIGKILL and
// draining the whole session.
//
// In TestFailFastSplitLanes, the writers that raced t.TempDir() cleanup were
// descendants of the fail-fast-cancelled sibling lane (the check runner and its
// child shell processes in a child process group writing argv/actual/changed):
// sending SIGKILL without waiting allowed them to keep writing after runSplit
// returned. Starting the worker with Setsid keeps every child process group
// (such as checks started via job.Run) inside the worker's session, and
// drainSplitSession SIGKILLs and waits for every live process in that session
// to exit before runSplitWorker returns.
func runSplitWorker(cmd *exec.Cmd, grace time.Duration) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = grace
	if err := cmd.Start(); err != nil {
		return err
	}
	err := cmd.Wait()
	if cmd.Process != nil {
		if drainErr := drainSplitSession(cmd.Process.Pid); drainErr != nil {
			err = errors.Join(err, drainErr)
		}
	}
	return err
}

type splitProcMember struct {
	pid  int
	pgrp int
	sid  int
}

func parseSplitProcStat(data []byte) (state byte, pgrp, sid int, ok bool) {
	i := bytes.LastIndexByte(data, ')')
	if i < 0 || i+2 >= len(data) {
		return 0, 0, 0, false
	}
	fields := strings.Fields(string(data[i+1:]))
	if len(fields) < 4 || len(fields[0]) == 0 {
		return 0, 0, 0, false
	}
	pgrp, err1 := strconv.Atoi(fields[2])
	sid, err2 := strconv.Atoi(fields[3])
	if err1 != nil || err2 != nil {
		return 0, 0, 0, false
	}
	return fields[0][0], pgrp, sid, true
}

// liveSplitSessionMembers returns every live (non-zombie) process in session
// sid or process group sid.
func liveSplitSessionMembers(sid int) []splitProcMember {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	self := os.Getpid()
	var live []splitProcMember
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 || pid == self {
			continue
		}
		data, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		state, pgrp, s, ok := parseSplitProcStat(data)
		if !ok || state == 'Z' || state == 'X' {
			continue
		}
		if s == sid || pgrp == sid {
			live = append(live, splitProcMember{pid: pid, pgrp: pgrp, sid: s})
		}
	}
	return live
}

// drainSplitSession sends SIGKILL to every live process in session sid —
// including descendants in child process groups — and waits until none remain.
func drainSplitSession(sid int) error {
	var firstErr error
	if err := syscall.Kill(-sid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		firstErr = err
	}
	deadline := time.Now().Add(splitDrainTimeout)
	for {
		live := liveSplitSessionMembers(sid)
		if len(live) == 0 {
			return firstErr
		}
		for _, m := range live {
			if m.pgrp > 0 {
				if err := syscall.Kill(-m.pgrp, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) && firstErr == nil {
					firstErr = err
				}
			}
			if err := syscall.Kill(m.pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) && firstErr == nil {
				firstErr = err
			}
		}
		if time.Now().After(deadline) {
			return errors.Join(firstErr, fmt.Errorf("split session %d still has live processes after %s", sid, splitDrainTimeout))
		}
		time.Sleep(splitDrainPoll)
	}
}
