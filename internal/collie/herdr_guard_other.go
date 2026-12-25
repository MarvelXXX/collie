//go:build !unix

package collie

import (
	"context"
	"os/exec"
	"syscall"
)

func enableChildSubreaper() error                        { return nil }
func configureHerdrGuardSysProcAttr(_ *exec.Cmd)         {}
func configureHerdrChildSysProcAttr(_ *exec.Cmd, _ bool) {}
func listDescendantProcs(_ int) []procTreeEntry          { return nil }
func listDescendantProcsErr(_ context.Context, _ int) ([]procTreeEntry, error) {
	return nil, errRootProcessNotFound
}
func processAlive(_ int) bool                          { return true }
func getProcessGroup(_ int) int                        { return 0 }
func signalProcess(_ int, _ syscall.Signal) error      { return nil }
func signalProcessGroup(_ int, _ syscall.Signal) error { return nil }
func closeOnExecFD(_ int)                              {}
func reapOrphanZombies()                               {}
