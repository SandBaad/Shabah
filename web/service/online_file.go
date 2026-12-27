package service

// The shabah command shows how many people are online. It cannot ask the running
// panel without a login, so the panel leaves the number, and nothing else, where
// only root can read it.

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const onlineFileEvery = 10 * time.Second

// in memory, so it is gone with the server
var onlineFile = "/run/shabah/online"

// peopleOnline counts like the overview: somebody with two configs is one.
func peopleOnline() (int, error) {
	here := map[string]bool{}
	for _, u := range OnlineNow() {
		here[u.Email] = true
	}
	if len(here) == 0 {
		return 0, nil
	}
	people, err := (&PersonService{}).List()
	if err != nil {
		return 0, err
	}
	n := 0
	for i := range people {
		for _, c := range people[i].Configs {
			if here[c.Email] {
				n++
				break
			}
		}
	}
	return n, nil
}

func writeOnlineFile() {
	n, err := peopleOnline()
	// a joined server does not know the clients of the others
	if err != nil || LoadNodeIdentity() != nil {
		os.Remove(onlineFile)
		return
	}
	if os.MkdirAll(filepath.Dir(onlineFile), 0o700) != nil {
		return
	}
	_ = os.WriteFile(onlineFile, []byte(strconv.Itoa(n)+"\n"), 0o600)
}

// StartOnlineFile keeps the number up to date while the panel runs.
func StartOnlineFile(ctx context.Context) {
	go func() {
		defer os.Remove(onlineFile)
		for {
			change := OnlineChanged()
			writeOnlineFile()
			select {
			case <-ctx.Done():
				return
			case <-time.After(onlineFileEvery):
			}
			select {
			case <-ctx.Done():
				return
			case <-change:
			}
		}
	}()
}
