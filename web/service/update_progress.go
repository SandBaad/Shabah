package service

// How far an update is, for this panel and for every server that follows it.
// Joined servers get their files from this panel, so it can see their progress
// without asking them, whatever version they run.

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/alireza0/x-ui/config"
)

const (
	// parts of the bar of a joined server: this panel gets the file, hands it
	// over, and the server checks and installs it
	barFetched   = 15
	barSent      = 85
	barInstalled = 90

	fleetDoneFor = time.Minute // how long "all are ready" stays
)

// arriving keeps the full size of files that are being downloaded, by the
// name of the unfinished file.
var arriving sync.Map

// fileArrived is how much of a file is here, in percent.
func fileArrived(file string) int {
	if i, err := os.Stat(file); err == nil && i.Size() > 0 {
		return 100
	}
	total, ok := arriving.Load(file + ".part")
	if !ok || total.(int64) <= 0 {
		return 0
	}
	i, err := os.Stat(file + ".part")
	if err != nil {
		return 0
	}
	return int(min(99, 100*i.Size()/total.(int64)))
}

func releaseFile(kind, version, plat string) string {
	ext := ".tar.gz"
	if kind == updateCore {
		ext = ".zip"
	}
	return filepath.Join(updateDir(), kind+"-"+trimV(version)+"-"+plat+ext)
}

// handover is one file on its way to a joined server.
type handover struct{ at, size int64 }

func (h handover) percent() int {
	if h.size <= 0 {
		return 0
	}
	return int(100 * h.at / h.size)
}

// counted notes how far the server behind it has read the file.
type counted struct {
	io.ReadSeeker
	node int
	size int64
	at   int64
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.ReadSeeker.Read(p)
	if c.at += int64(n); n > 0 {
		roll.mu.Lock()
		roll.sent[c.node] = handover{c.at, c.size}
		roll.mu.Unlock()
	}
	return n, err
}

func (c *counted) Seek(off int64, whence int) (int64, error) {
	at, err := c.ReadSeeker.Seek(off, whence)
	c.at = at
	return at, err
}

// turnProgress is the state and the bar of the server whose turn it is.
func turnProgress(h handover, started bool) (string, int) {
	switch {
	case !started:
		return "downloading", barFetched
	case h.at >= h.size:
		return "installing", barInstalled
	default:
		return "downloading", barFetched + h.percent()*(barSent-barFetched)/100
	}
}

// followsTo says whether the others get this version once this panel has it.
func (s *RolloutService) followsTo(version string) bool {
	v, _ := s.settingService.getString("netFollowAnswer")
	return s.Auto() || v == "yes "+trimV(version)
}

// Warm gets the files for the servers that still have to follow, so that the
// first one can start at its next report instead of the one after it.
func (s *RolloutService) Warm() {
	ns, err := s.nodes()
	if err != nil {
		return
	}
	auto, _ := s.follow()
	for i := range ns {
		if ns[i].online && s.needs(&ns[i], "", auto) == updatePanel {
			roll.file(updatePanel, config.GetVersion(), ns[i].rep.Platform)
		}
	}
}

type fleetSeen struct {
	mu   sync.Mutex
	ran  bool
	done time.Time
}

var fleetWas fleetSeen

// fleet lists this panel and the servers that take part in a Shabah update.
// The state is "", running, failed or done.
func (s *SelfUpdateService) fleet() (rows []NodeUpdateView, state string) {
	v, err := s.rollout.View()
	if err != nil || v.Member {
		return nil, ""
	}
	selfUp.mu.Lock()
	phase, target := selfUp.phase, selfUp.target
	selfUp.mu.Unlock()
	if phase != "" {
		rows = slices.Clone(v.Nodes[:1])
		if !s.rollout.followsTo(target) {
			return rows, "running"
		}
		for _, n := range v.Nodes[1:] {
			if n.State == "old" || n.blocked || !versionLess(n.Panel, target) {
				continue
			}
			n.State, n.Percent, n.Error = "waiting", 0, ""
			if !n.Online {
				n.State = "offline"
			}
			rows = append(rows, n)
		}
		return rows, "running"
	}

	if yes, _ := s.rollout.follow(); yes {
		for i, n := range v.Nodes {
			pending := n.step == updatePanel
			if i > 0 && !pending && trimV(n.Panel) != trimV(config.GetVersion()) {
				continue
			}
			if !pending { // whatever its Xray does, this step is done
				n.State, n.Percent, n.Error = "ok", 100, ""
			}
			rows = append(rows, n)
			switch {
			case n.State == "failed":
				state = "failed"
			case pending && n.Online && state == "":
				state = "running"
			}
		}
	}
	if v.Paused && state == "running" {
		state = "failed" // everyone waits until the admin decides
	}
	f := &fleetWas
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case state == "running":
		f.ran = true
	case state == "" && f.ran:
		f.ran, f.done = false, time.Now()
	}
	if state == "" && time.Since(f.done) < fleetDoneFor {
		state = "done"
	}
	if state == "" {
		return nil, ""
	}
	return rows, state
}
