//go:build !linux

package service

import "os/exec"

func dieWithPanel(*exec.Cmd) {}
