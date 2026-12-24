//go:build !linux

package service

import "errors"

func busyAddresses(map[uint16]bool) map[string]bool { return nil }

func closeConnections(map[string]bool, map[uint16]bool) error {
	return errors.New("not supported here")
}
