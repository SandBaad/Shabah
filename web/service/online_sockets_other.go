//go:build !linux

package service

func busyAddresses(map[uint16]bool) map[string]bool { return nil }
