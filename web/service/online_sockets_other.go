//go:build !linux

package service

import (
	"context"
	"errors"
)

func readSockets(map[uint16]bool) (map[string]peerSockets, bool) { return nil, false }

func closeConnections(map[string]bool, map[uint16]bool) error {
	return errors.New("not supported here")
}

func tcpLooks(map[uint16]bool) ([]connLook, error) { return nil, errors.New("not supported here") }

func tcpEnds(context.Context, chan<- connEnd) bool { return false }
