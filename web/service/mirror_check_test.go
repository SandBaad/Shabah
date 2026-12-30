package service

import (
	"errors"
	"testing"
	"time"

	"github.com/alireza0/x-ui/database/model"
)

// The user of a check goes for sure: if the core cannot be asked right now, it
// is asked again with every look, whatever comes in between.
func TestCheckUserIsTakenOut(t *testing.T) {
	was := letCheckIn
	defer func() { letCheckIn = was }()
	down := false
	in := map[string]bool{}
	letCheckIn = func(now *mirrorCheck, gone []*mirrorCheck) ([]string, []*mirrorCheck, error) {
		if down {
			return nil, gone, errors.New("no answer")
		}
		for _, g := range gone {
			delete(in, g.Name)
		}
		if now == nil {
			return nil, nil, nil
		}
		in[now.Name] = true
		return []string{"a"}, nil, nil
	}
	check := func(name string) *mirrorCheck {
		return &mirrorCheck{Name: name, For: 60, Clients: map[string]model.Client{"a": {Email: name}}}
	}
	m := &mirrorNodeState{}
	m.checkUsers(check("one"), true)
	if !in["one"] || len(m.checkIn) != 1 {
		t.Fatal("not let in", in)
	}
	down = true
	m.checkUsers(nil, true)
	m.checkUsers(check("two"), true)
	m.checkUsers(nil, false)
	down = false
	m.checkUsers(check("two"), true)
	if in["one"] || !in["two"] {
		t.Error("after a while without the core's answer:", in)
	}
	m.mu.Lock()
	m.checkEnd = time.Now().Add(-time.Second) // the main panel is gone in the middle of it
	m.mu.Unlock()
	m.checkUsers(nil, false)
	if len(in) != 0 || len(m.checkGone) != 0 {
		t.Error("left in the core", in, m.checkGone)
	}
}
