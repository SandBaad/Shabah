package service

// Watching GitHub for a newer Shabah and putting it on this panel. The other
// servers of the network follow through the rollout, if the admin wants that.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/logger"
)

const (
	ChannelStable = "stable"
	ChannelDev    = "dev"

	updateCheckEvery = 15 * time.Minute
	updateLookEvery  = 2 * time.Minute // while somebody has the panel open
)

// overridden by tests
var panelReleasesAPI = "https://api.github.com/repos/SandBaad/Shabah/releases?per_page=30"

var (
	ErrNoUpdate     = errors.New("there is no newer version")
	ErrMainUpdates  = errors.New("this server belongs to a main panel; it is updated from there")
	ErrCheckTooSoon = errors.New("just checked; try again in a minute")
)

// PanelRelease is one published Shabah.
type PanelRelease struct {
	Version   string `json:"version"`
	Dev       bool   `json:"dev"`
	Notes     string `json:"notes"`
	URL       string `json:"url"`
	Published string `json:"published"`
}

// UpdateState is what every page knows about updates.
type UpdateState struct {
	Current string        `json:"current"`
	Channel string        `json:"channel"`
	Latest  *PanelRelease `json:"latest"` // the newest of the channel, if newer than this one
	Checked int64         `json:"checked"`
	// why the last look at GitHub failed
	CheckError string `json:"checkError,omitempty"`
	// "", downloading, installing
	Phase    string `json:"phase"`
	Progress int    `json:"progress"`
	Target   string `json:"target"`
	Error    string `json:"error,omitempty"`
	Block    string `json:"block,omitempty"` // why this panel cannot update itself
	Member   bool   `json:"member"`
	Servers  int    `json:"servers"` // others that can follow
	All      bool   `json:"all"`     // they always do, without a question
	// older than this panel, and nobody has decided about them yet
	Behind int `json:"behind"`
}

type selfUpdate struct {
	mu       sync.Mutex
	releases []PanelRelease
	etag     string
	checked  time.Time
	looked   time.Time // also when it failed
	checkErr string
	phase    string
	target   string
	file     string // being downloaded
	size     int64
	err      string
}

var selfUp = &selfUpdate{}

type SelfUpdateService struct {
	settingService SettingService
	rollout        RolloutService
}

func (s *SelfUpdateService) Channel() string {
	if c, err := s.settingService.getString("updateChannel"); err == nil && c == ChannelDev {
		return ChannelDev
	}
	return ChannelStable
}

func (s *SelfUpdateService) SetChannel(c string) error {
	if c != ChannelStable && c != ChannelDev {
		return errors.New("unknown channel")
	}
	return s.settingService.setString("updateChannel", c)
}

// Check asks GitHub for the list of releases. An unchanged list costs nothing
// of GitHub's hourly allowance.
func (s *SelfUpdateService) Check(ctx context.Context) error {
	u := selfUp
	u.mu.Lock()
	etag := u.etag
	u.looked = time.Now()
	u.mu.Unlock()
	list, tag, err := fetchReleases(ctx, etag)
	u.mu.Lock()
	defer u.mu.Unlock()
	if err != nil {
		u.checkErr = err.Error()
		return err
	}
	u.checked, u.checkErr = time.Now(), ""
	if tag != "" {
		u.releases, u.etag = list, tag
	}
	return nil
}

// Look asks again, in the background, when somebody has the panel open and the
// last answer is not from just now. A new version used to show up only after
// a quarter of an hour, or after pressing the button.
func (s *SelfUpdateService) Look() {
	u := selfUp
	u.mu.Lock()
	due := u.phase == "" && !u.looked.IsZero() && time.Since(u.looked) > updateLookEvery
	if due {
		u.looked = time.Now()
	}
	u.mu.Unlock()
	if !due || LoadNodeIdentity() != nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := s.Check(ctx); err != nil {
			logger.Debug("update check: ", err)
		}
	}()
}

// CheckNow is the button; it does not let anyone hammer GitHub.
func (s *SelfUpdateService) CheckNow() error {
	selfUp.mu.Lock()
	soon := selfUp.checkErr == "" && time.Since(selfUp.checked) < 20*time.Second
	selfUp.mu.Unlock()
	if soon {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return s.Check(ctx)
}

// fetchReleases returns an empty tag when nothing changed.
func fetchReleases(ctx context.Context, etag string) ([]PanelRelease, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, panelReleasesAPI, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Shabah")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("GitHub is not reachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return nil, "", nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("GitHub answered %s", resp.Status)
	}
	var raw []struct {
		Tag       string `json:"tag_name"`
		Draft     bool   `json:"draft"`
		Pre       bool   `json:"prerelease"`
		Body      string `json:"body"`
		URL       string `json:"html_url"`
		Published string `json:"published_at"`
		Assets    []struct {
			Name string `json:"name"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&raw); err != nil {
		return nil, "", err
	}
	// a release appears before all its files are built: only complete ones count
	file := "x-ui-linux-" + platform() + ".tar.gz"
	out := []PanelRelease{}
	complete := true
	for _, r := range raw {
		if r.Draft || !versionRe.MatchString(r.Tag) {
			continue
		}
		have := map[string]bool{}
		for _, a := range r.Assets {
			have[a.Name] = true
		}
		if !have[file] || !have[file+".sha256"] {
			complete = complete && !versionLess(config.GetVersion(), r.Tag)
			continue
		}
		out = append(out, PanelRelease{Version: trimV(r.Tag), Dev: r.Pre || IsDevVersion(r.Tag), Notes: truncateRunes(strings.TrimSpace(r.Body), 6000), URL: r.URL, Published: r.Published})
	}
	tag := resp.Header.Get("ETag")
	if tag == "" || !complete {
		tag = "-" // take this list, but ask for the whole one again next time
	}
	return out, tag, nil
}

// newest picks what this panel could install. The dev channel also gets stable
// versions; nobody is ever offered an older one, because the database only
// moves forward.
func newest(list []PanelRelease, channel, current string) *PanelRelease {
	var best *PanelRelease
	for i := range list {
		r := &list[i]
		if r.Dev && channel != ChannelDev || !versionLess(current, r.Version) {
			continue
		}
		if best == nil || versionLess(best.Version, r.Version) {
			best = r
		}
	}
	if best == nil {
		return nil
	}
	c := *best
	return &c
}

func (s *SelfUpdateService) State() UpdateState {
	st := UpdateState{Current: config.GetVersion(), Channel: s.Channel(), Block: selfUpdateBlock(), Member: LoadNodeIdentity() != nil, All: s.rollout.Auto()}
	if ns, err := s.rollout.nodes(); err == nil {
		st.Servers = len(ns)
	}
	if !st.Member {
		st.Behind = s.rollout.unasked()
	}
	u := selfUp
	u.mu.Lock()
	defer u.mu.Unlock()
	st.Latest = newest(u.releases, st.Channel, st.Current)
	if !u.checked.IsZero() {
		st.Checked = u.checked.Unix()
	}
	st.CheckError, st.Phase, st.Target, st.Error = u.checkErr, u.phase, u.target, u.err
	if u.phase == "downloading" && u.size > 0 {
		for _, n := range []string{u.file + ".part", u.file} {
			if i, err := os.Stat(n); err == nil {
				st.Progress = int(min(99, 100*i.Size()/u.size))
				break
			}
		}
	}
	if st.Member {
		st.Latest = nil // the main panel decides
	}
	return st
}

// Start installs the newest version of the channel on this panel. all says
// whether the other servers follow; they do so after this panel is back.
func (s *SelfUpdateService) Start(version string, all bool) error {
	st := s.State()
	switch {
	case st.Member:
		return ErrMainUpdates
	case st.Block != "":
		return errors.New(st.Block)
	case st.Latest == nil || st.Latest.Version != trimV(version):
		return ErrNoUpdate
	case s.rollout.target() != "":
		return ErrRolloutActive
	}
	u := selfUp
	u.mu.Lock()
	if u.phase != "" {
		u.mu.Unlock()
		return ErrUpdateBusy
	}
	u.phase, u.target, u.err, u.size = "downloading", trimV(version), "", 0
	u.file = filepath.Join(updateDir(), "panel-"+trimV(version)+"-"+platform()+".tar.gz")
	u.mu.Unlock()
	if err := s.rollout.Answer(version, all); err != nil {
		u.finish(err)
		return err
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
		defer cancel()
		if n, err := remoteSize(ctx, panelReleaseURL+"/"+trimV(version)+"/x-ui-linux-"+platform()+".tar.gz"); err == nil {
			u.mu.Lock()
			u.size = n
			u.mu.Unlock()
		}
		f, err := FetchRelease(ctx, updatePanel, version, platform())
		if err != nil {
			u.finish(err)
			return
		}
		u.mu.Lock()
		u.phase = "installing"
		u.mu.Unlock()
		saveUpdateResult(UpdateResult{Kind: updatePanel, Version: trimV(version)})
		if err := InstallPanel(filepath.Join(updateDir(), f.Name), version, 0); err != nil {
			u.finish(err)
			return
		}
		// this process is stopped in a moment; if not, say so
		time.Sleep(2 * time.Minute)
		u.finish(errors.New("the update did not start; see: journalctl -u shabah-update"))
	}()
	return nil
}

// Others answers for the servers that are older than this panel.
func (s *SelfUpdateService) Others(yes bool) error {
	if LoadNodeIdentity() != nil {
		return ErrMainUpdates
	}
	return s.rollout.Answer(config.GetVersion(), yes)
}

func (u *selfUpdate) finish(err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.phase = ""
	if err != nil {
		u.err = err.Error()
		logger.Warningf("updating Shabah to %s failed: %v", u.target, err)
	}
}

func remoteSize(ctx context.Context, url string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.ContentLength, nil
}

// StartUpdateWatch looks for new versions as long as the panel runs, and
// accepts this version if an update script is waiting for it.
func StartUpdateWatch(ctx context.Context, webOK func() bool) {
	s := &SelfUpdateService{}
	if LoadNodeIdentity() == nil {
		// what the script left behind after going back to this version
		if r := loadUpdateResult(); r != nil && r.Kind == updatePanel && r.Error != "" && versionLess(config.GetVersion(), r.Version) {
			selfUp.mu.Lock()
			selfUp.err, selfUp.target = r.Error, r.Version
			selfUp.mu.Unlock()
		}
		go acceptUpdate(ctx, webOK)
	}
	go func() {
		wait := 20 * time.Second
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = updateCheckEvery + time.Duration(rand.Int64N(int64(2*time.Minute)))
			if LoadNodeIdentity() != nil {
				continue
			}
			c, cancel := context.WithTimeout(ctx, 30*time.Second)
			if err := s.Check(c); err != nil {
				logger.Debug("update check: ", err)
			}
			cancel()
		}
	}()
}

// acceptUpdate tells the update script that this version works: its pages
// answer, and Xray runs if it ran before. Otherwise the script goes back.
func acceptUpdate(ctx context.Context, webOK func() bool) {
	x := &XrayService{}
	good := 0
	for range 80 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		_, err := os.Stat(coreRanFile())
		if webOK() && (err != nil || x.IsXrayRunning()) {
			good++
		} else {
			good = 0
		}
		if good >= 3 {
			confirmPanel()
			os.Remove(coreRanFile())
			return
		}
	}
	logger.Warning("this version did not come up properly; a waiting update goes back to the previous one")
}
