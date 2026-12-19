//go:build !linux

package service

import (
	"errors"
	"syscall"
)

func bindToDevice(dev string) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		return errors.New("private tunnels need Linux")
	}
}
