package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"
)

// Joining a main panel from this panel's Servers page. One attempt at a time;
// the page polls JoinStatus.

type JoinState struct {
	Phase       string `json:"phase"` // idle, connecting, waiting, done, failed
	Fingerprint string `json:"fingerprint,omitempty"`
	Error       string `json:"error,omitempty"`
	ErrorKey    string `json:"errorKey,omitempty"` // text on the page; Error is the detail then
}

var (
	joinMu     sync.Mutex
	joinState  = JoinState{Phase: "idle"}
	joinCancel context.CancelFunc
)

func setJoin(f func(*JoinState)) {
	joinMu.Lock()
	f(&joinState)
	joinMu.Unlock()
}

func setJoinFingerprint(fp string) {
	setJoin(func(s *JoinState) {
		if s.Phase == "connecting" {
			s.Phase, s.Fingerprint = "waiting", fp
		}
	})
}

func JoinStatus() JoinState {
	joinMu.Lock()
	defer joinMu.Unlock()
	return joinState
}

// StartJoin checks the code and starts joining in the background.
func StartJoin(code string) error {
	code = strings.TrimSpace(code)
	jc, err := ParseJoinCode(code)
	if err != nil {
		return err
	}
	if time.Now().Unix() > jc.Exp {
		return ErrCodeExpired
	}
	if LoadNodeIdentity() != nil {
		return errors.New("this server already belongs to a network")
	}
	if (&ClusterService{}).HasNodes() {
		return errors.New("this server is a main panel with its own servers; it cannot join another one")
	}
	joinMu.Lock()
	if joinState.Phase == "connecting" || joinState.Phase == "waiting" {
		joinMu.Unlock()
		return errors.New("already joining")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 31*time.Minute)
	joinCancel = cancel
	joinState = JoinState{Phase: "connecting"}
	joinMu.Unlock()
	go func() {
		defer cancel()
		err := JoinCluster(ctx, code, io.Discard)
		if err == nil {
			StartNodeAgent()
		}
		setJoin(func(s *JoinState) {
			if err != nil {
				s.Phase, s.Error = "failed", err.Error()
				var je *JoinError
				if errors.As(err, &je) {
					s.ErrorKey, s.Error = je.Key, je.Detail
				}
				if errors.Is(err, context.Canceled) {
					s.Phase, s.Error = "idle", ""
				}
			} else {
				s.Phase, s.Error = "done", ""
			}
		})
	}()
	return nil
}

func CancelJoin() {
	joinMu.Lock()
	c := joinCancel
	joinMu.Unlock()
	if c != nil {
		c()
	}
}
