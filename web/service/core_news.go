package service

import (
	"sync"
	"time"

	"github.com/alireza0/x-ui/logger"
)

// coreNews remembers the newest stable Xray its makers have published, so the
// panel can say that there is one. Nothing is installed by itself.
var coreNews = &coreNewsState{}

type coreNewsState struct {
	mu     sync.Mutex
	latest string
	next   time.Time
}

func (n *coreNewsState) take(rs []Release) {
	best := ""
	for _, r := range rs {
		if !r.Test && (best == "" || versionLess(best, r.TagName)) {
			best = r.TagName
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if best != "" {
		n.latest = trimV(best)
	}
}

// newer returns the newest version if it is newer than the given one.
func (n *coreNewsState) newer(than string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if versionLess(than, n.latest) {
		return n.latest
	}
	return ""
}

// LookForCore asks twice a day, and sooner again after a failure. A server
// that follows a main panel does not choose its core.
func LookForCore() {
	if LoadNodeIdentity() != nil {
		return
	}
	n := coreNews
	n.mu.Lock()
	due := time.Now().After(n.next)
	if due {
		n.next = time.Now().Add(time.Hour)
	}
	n.mu.Unlock()
	if !due {
		return
	}
	if _, err := (&ServerService{}).GetXrayVersions(); err != nil {
		logger.Debug("looking for a new Xray: ", err)
		return
	}
	n.mu.Lock()
	n.next = time.Now().Add(12 * time.Hour)
	n.mu.Unlock()
}
