//go:build darwin

package collie

import (
	"context"
	"os/exec"
	"syscall"
	"time"
)

func enableChildSubreaper() error {
	// macOS does not provide Linux's PR_SET_CHILD_SUBREAPER; teardown snapshots
	// the full descendant tree via `ps` before signaling the direct child and
	// sweeps both captured PIDs/PGIDs and any remaining descendants.
	return nil
}

func configureHerdrGuardSysProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func configureHerdrChildSysProcAttr(cmd *exec.Cmd, _ bool) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func listDescendantProcs(rootPID int) []procTreeEntry {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	procs, _ := listDescendantProcsErr(ctx, rootPID)
	return procs
}

func listDescendantProcsErr(ctx context.Context, rootPID int) ([]procTreeEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if rootPID <= 1 {
		return nil, errRootProcessNotFound
	}
	out, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,pgid=,stat=").Output()
	if err != nil {
		return nil, err
	}
	desc, found := descendantsFromTableVerified(rootPID, parsePSProcTable(string(out)))
	if !found {
		return nil, errRootProcessNotFound
	}
	return desc, nil
}
