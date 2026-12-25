package service

import (
	"os/exec"
	"syscall"
)

// dieWithPanel ends the tunnels' core if the panel is killed: it would hold
// the ports, and nobody would tell it anything any more.
func dieWithPanel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
