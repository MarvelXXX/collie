//go:build linux

package collie

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

// linuxPRSetChildSubreaper is PR_SET_CHILD_SUBREAPER from <linux/prctl.h>.
// Making the isolated guard process a child subreaper ensures any grandchild
// spawned by herdr (including PTY shells that call setsid and spawn coding
// agents) is reparented back to the guard rather than PID 1, so the guard can
// guarantee zero surviving orphan processes on teardown.
const linuxPRSetChildSubreaper = 36

func enableChildSubreaper() error {
	_, _, errno := syscall.Syscall(syscall.SYS_PRCTL, linuxPRSetChildSubreaper, 1, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func configureHerdrGuardSysProcAttr(cmd *exec.Cmd) {
	// Place the guard in its own process group so killing the parent's process
	// group does not SIGKILL the guard before it completes graceful + tree-kill
	// teardown of herdr and its PTY descendants. Parent death is detected
	// immediately via kernel-closed pipe EOF and parent-PID polling.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func configureHerdrChildSysProcAttr(cmd *exec.Cmd, withParentDeathSig bool) {
	attr := &syscall.SysProcAttr{Setpgid: true}
	if withParentDeathSig {
		// Safety net if the guard itself is ever SIGKILLed directly.
		// Callers using withParentDeathSig=true must call Start() on a locked
		// OS thread that outlives the child so Go thread exits cannot fire early.
		attr.Pdeathsig = syscall.SIGTERM
	}
	cmd.SysProcAttr = attr
}

func listDescendantProcs(rootPID int) []procTreeEntry {
	procs, _ := listDescendantProcsErr(context.Background(), rootPID)
	return procs
}

func listDescendantProcsErr(ctx context.Context, rootPID int) ([]procTreeEntry, error) {
	if rootPID <= 1 {
		return nil, errRootProcessNotFound
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// Verify the root shell process itself exists and is live (not zombie/dead)
	// before trusting an empty descendant list as an idle local pane.
	rootRaw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(rootPID), "stat"))
	if err != nil {
		return nil, errRootProcessNotFound
	}
	if rpid, _, _, rstate, ok := parseLinuxProcStat(string(rootRaw)); !ok || rpid != rootPID || rstate == 'Z' || rstate == 'X' || rstate == 'x' {
		return nil, errRootProcessNotFound
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	table := make([]procTreeEntry, 0, len(entries))
	for _, de := range entries {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !de.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(de.Name()); err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", de.Name(), "stat"))
		if err != nil {
			continue
		}
		pid, ppid, pgrp, state, ok := parseLinuxProcStat(string(raw))
		if !ok || state == 'Z' || state == 'X' || state == 'x' {
			continue
		}
		table = append(table, procTreeEntry{PID: pid, PPID: ppid, PGID: pgrp})
	}
	desc, found := descendantsFromTableVerified(rootPID, table)
	if !found {
		return nil, errRootProcessNotFound
	}
	return desc, nil
}
