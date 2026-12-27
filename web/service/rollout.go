package service

// The main panel keeps every server of its network on one Xray version and,
// after its own update, on one Shabah version. Servers change one at a time:
// backups first, then exits, then entries, and this server last. The first
// failure stops the rollout, so a bad version never reaches the next server.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
)

const (
	nodeOnlineFor = 100 * time.Second
	turnTimeout   = 12 * time.Minute
)

var (
	ErrMainDecides   = errors.New("this server belongs to a main panel; change the Xray version there")
	ErrRolloutActive = errors.New("a version change is already running")
)

// NodeUpdateReport is the part of a heartbeat about versions.
type NodeUpdateReport struct {
	Platform string `json:"platform"`
	Core     string `json:"core"`
	// why this server cannot replace its own panel ("" = it can)
	PanelBlock string        `json:"panelBlock,omitempty"`
	Busy       string        `json:"busy,omitempty"` // core | panel while installing
	Last       *UpdateResult `json:"last,omitempty"`
}

type nodeVersions struct {
	model.Node
	rep    NodeUpdateReport
	knows  bool // reports versions at all (Shabah 1.8 or newer)
	online bool
}

// NodeUpdateView is one line of the versions list on the Servers page.
type NodeUpdateView struct {
	Id     int    `json:"id"` // 0 = this server
	Name   string `json:"name"`
	Role   string `json:"role"`
	Online bool   `json:"online"`
	Core   string `json:"core"`
	Panel  string `json:"panel"`
	// ok | waiting | preparing | downloading | installing | failed | offline | old | manual | behind
	State   string `json:"state"`
	Percent int    `json:"percent"` // of the step that is running
	Error   string `json:"error,omitempty"`

	step    string // what it still has to install
	blocked bool   // cannot replace its own panel
}

type RolloutView struct {
	// the Xray version being rolled out ("" = nothing is running)
	Target string `json:"target"`
	Core   string `json:"core"`           // what every server should run
	News   string `json:"news,omitempty"` // a newer Xray is out
	Panel  string `json:"panel"`
	Auto   bool   `json:"auto"` // servers follow this panel's Shabah version
	Paused bool   `json:"paused"`
	Error  string `json:"error,omitempty"`
	// this panel follows another one, so it decides nothing itself
	Member bool             `json:"member"`
	Nodes  []NodeUpdateView `json:"nodes"`
}

type rollout struct {
	mu       sync.Mutex
	turnNode int
	turnKind string
	turnTill time.Time
	sent     map[int]handover // files on their way to a server
	files    map[string]*UpdateFile
	fetching map[string]bool
	fetchErr map[string]fetchFailure
	selfBusy bool
	selfErr  string
}

type fetchFailure struct {
	msg string
	at  time.Time
}

var roll = &rollout{sent: map[int]handover{}, files: map[string]*UpdateFile{}, fetching: map[string]bool{}, fetchErr: map[string]fetchFailure{}}

type RolloutService struct {
	settingService SettingService
}

func (s *RolloutService) target() string {
	v, _ := s.settingService.getString("netCoreTarget")
	return v
}

func (s *RolloutService) attempt() int {
	v, _ := s.settingService.getString("netAttempt")
	n, _ := strconv.Atoi(v)
	return n
}

// Auto says that the other servers always follow, without a question.
func (s *RolloutService) Auto() bool {
	b, err := s.settingService.getBool("netFollowAlways")
	return err == nil && b
}

func (s *RolloutService) SetAuto(on bool) error {
	if err := s.settingService.setBool("netFollowAlways", on); err != nil || on {
		return err
	}
	return s.Answer(config.GetVersion(), false) // also stops the ones still waiting
}

// Answer keeps what the admin said when asked whether the other servers get
// this version too.
func (s *RolloutService) Answer(version string, yes bool) error {
	word := "no "
	if yes {
		word = "yes "
	}
	return s.settingService.setString("netFollowAnswer", word+trimV(version))
}

// follow says whether the other servers get the version of this panel, and
// asked whether the admin decided that.
func (s *RolloutService) follow() (yes, asked bool) {
	if s.Auto() {
		return true, true
	}
	v, _ := s.settingService.getString("netFollowAnswer")
	word, version, _ := strings.Cut(v, " ")
	asked = version == trimV(config.GetVersion())
	return asked && word == "yes", asked
}

// unasked counts the servers that are older than this panel and nobody has
// decided about yet.
func (s *RolloutService) unasked() int {
	if _, asked := s.follow(); asked {
		return 0
	}
	ns, err := s.nodes()
	if err != nil {
		return 0
	}
	n := 0
	for i := range ns {
		if s.needs(&ns[i], "", true) == updatePanel {
			n++
		}
	}
	return n
}

// wantCore is the Xray version all servers should have.
func (s *RolloutService) wantCore() string {
	if t := s.target(); t != "" {
		return t
	}
	return InstalledCoreVersion()
}

var roleRank = map[string]int{"backup": 0, "exit": 1, "entry": 2}

func (s *RolloutService) nodes() ([]nodeVersions, error) {
	var ns []model.Node
	if err := database.GetDB().Where("status = ?", "active").Order("id").Find(&ns).Error; err != nil {
		return nil, err
	}
	out := make([]nodeVersions, 0, len(ns))
	for _, n := range ns {
		v := nodeVersions{Node: n, online: time.Since(time.Unix(n.LastSeen, 0)) < nodeOnlineFor}
		var info struct {
			Update *NodeUpdateReport `json:"update"`
		}
		if json.Unmarshal([]byte(n.Info), &info) == nil && info.Update != nil {
			v.rep, v.knows = *info.Update, true
		}
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool { return roleRank[out[i].Role] < roleRank[out[j].Role] })
	return out, nil
}

// needs says what a server still has to install; the panel comes first.
func (s *RolloutService) needs(n *nodeVersions, core string, auto bool) string {
	if !n.knows {
		return ""
	}
	if auto && panelBlock(n) == "" && versionLess(n.Version, config.GetVersion()) {
		return updatePanel
	}
	// a server without an Xray file is a pure relay and stays one
	if core != "" && n.rep.Core != "" && trimV(n.rep.Core) != trimV(core) {
		return updateCore
	}
	return ""
}

// firstDevVersion is the first Shabah that can install test versions.
var firstDevVersion = "1.10.0-dev.1"

// panelBlock says why a server cannot get this panel's version.
func panelBlock(n *nodeVersions) string {
	if n.rep.PanelBlock == "" && IsDevVersion(config.GetVersion()) && versionLess(n.Version, firstDevVersion) {
		return "needs Shabah 1.10.0 or newer before it can follow a test version"
	}
	return n.rep.PanelBlock
}

// failure returns why this server's current step failed, if it did.
func (s *RolloutService) failure(n *nodeVersions, kind, core string, attempt int) string {
	l := n.rep.Last
	if l == nil || l.Error == "" || l.Kind != kind || l.Attempt != attempt {
		return ""
	}
	want := core
	if kind == updatePanel {
		want = config.GetVersion()
	}
	if trimV(l.Version) != trimV(want) {
		return ""
	}
	return l.Error
}

func fileKey(kind, version, plat string) string { return kind + "/" + trimV(version) + "/" + plat }

// file returns a ready release file, or starts fetching it.
func (r *rollout) file(kind, version, plat string) *UpdateFile {
	k := fileKey(kind, version, plat)
	r.mu.Lock()
	defer r.mu.Unlock()
	if f := r.files[k]; f != nil {
		if _, err := os.Stat(filepath.Join(updateDir(), f.Name)); err == nil {
			c := *f
			return &c
		}
		delete(r.files, k)
	}
	if r.fetching[k] {
		return nil
	}
	if e, ok := r.fetchErr[k]; ok && time.Since(e.at) < 2*time.Minute {
		return nil // GitHub is not reachable right now; tried again soon
	}
	r.fetching[k] = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		f, err := FetchRelease(ctx, kind, version, plat)
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.fetching, k)
		if err != nil {
			r.fetchErr[k] = fetchFailure{err.Error(), time.Now()}
			logger.Warningf("server network: cannot get %s %s for %s: %v", kind, version, plat, err)
			return
		}
		delete(r.fetchErr, k)
		r.files[k] = f
	}()
	return nil
}

func (r *rollout) fetchError(kind, version, plat string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fetchErr[fileKey(kind, version, plat)].msg
}

// OrderFor decides what a server that just reported should install now.
func (s *RolloutService) OrderFor(id int) *UpdateFile {
	ns, err := s.nodes()
	if err != nil {
		return nil
	}
	core, attempt := s.wantCore(), s.attempt()
	auto, _ := s.follow()
	var me *nodeVersions
	for i := range ns {
		if ns[i].Id == id {
			me = &ns[i]
		}
	}
	if me == nil {
		return nil
	}
	kind := s.needs(me, core, auto)

	roll.mu.Lock()
	if roll.turnNode != 0 {
		if done := roll.turnNode == id && kind != roll.turnKind; done || time.Now().After(roll.turnTill) {
			roll.turnNode = 0
		}
	}
	holder := roll.turnNode
	roll.mu.Unlock()
	if kind == "" {
		return nil
	}

	for i := range ns {
		n := &ns[i]
		k := s.needs(n, core, auto)
		if k == "" {
			continue
		}
		if s.failure(n, k, core, attempt) != "" {
			return nil // one failure stops everyone until the admin decides
		}
		if holder == 0 && n.online {
			holder = n.Id // the first server in order that still needs something
		}
	}
	if holder != id {
		return nil
	}
	version := core
	if kind == updatePanel {
		version = config.GetVersion()
	}
	f := roll.file(kind, version, me.rep.Platform)
	if f == nil {
		return nil
	}
	f.Attempt = attempt
	roll.mu.Lock()
	if roll.turnNode != id || roll.turnKind != kind {
		roll.turnNode, roll.turnKind, roll.turnTill = id, kind, time.Now().Add(turnTimeout)
		delete(roll.sent, id)
		logger.Infof("server network: %q is told to install %s %s", me.Name, kind, version)
	}
	roll.mu.Unlock()
	return f
}

// SetCore changes the Xray version of the whole network. With no other
// servers it returns when this one is done.
func (s *RolloutService) SetCore(version string) error {
	if !versionRe.MatchString(version) {
		return ErrBadVersion
	}
	if LoadNodeIdentity() != nil {
		return ErrMainDecides
	}
	if t := s.target(); t != "" && trimV(t) != trimV(version) {
		if v, err := s.View(); err == nil && !v.Paused {
			return ErrRolloutActive
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	f, err := FetchRelease(ctx, updateCore, version, platform())
	if err != nil {
		return err
	}
	file := filepath.Join(updateDir(), f.Name)
	ns, err := s.nodes()
	if err != nil {
		return err
	}
	others := false
	for i := range ns {
		if ns[i].knows && ns[i].rep.Core != "" {
			others = true
		}
	}
	if !others {
		return InstallCore(file, version)
	}
	// refuse a version that cannot run here before anyone else gets it
	if !installMu.TryLock() {
		return ErrUpdateBusy
	}
	next, err := prepareCore(file, version)
	if err == nil {
		os.Remove(next)
	}
	installMu.Unlock()
	if err != nil {
		return err
	}
	if err := s.bumpAttempt(); err != nil {
		return err
	}
	if err := s.settingService.setString("netCoreTarget", trimV(version)); err != nil {
		return err
	}
	roll.mu.Lock()
	roll.files[fileKey(updateCore, version, platform())] = f // the others usually need the same file
	roll.mu.Unlock()
	logger.Infof("server network: Xray %s will be installed on every server", version)
	s.Tick()
	return nil
}

func (s *RolloutService) bumpAttempt() error {
	roll.mu.Lock()
	roll.turnNode, roll.selfErr = 0, ""
	roll.fetchErr = map[string]fetchFailure{}
	roll.mu.Unlock()
	return s.settingService.setString("netAttempt", strconv.Itoa(s.attempt()+1))
}

// Retry repeats the failed step.
func (s *RolloutService) Retry() error {
	err := s.bumpAttempt()
	s.Tick()
	return err
}

// Cancel gives the new version up; servers that already have it go back to
// what this server runs.
func (s *RolloutService) Cancel() error {
	if err := s.settingService.setString("netCoreTarget", ""); err != nil {
		return err
	}
	return s.bumpAttempt()
}

// Tick finishes a rollout: when every reachable server has the new version,
// this one follows. Servers that are away catch up when they are back.
func (s *RolloutService) Tick() {
	t := s.target()
	if t == "" {
		return
	}
	ns, err := s.nodes()
	if err != nil {
		return
	}
	for i := range ns {
		if n := &ns[i]; n.online && s.needs(n, t, false) != "" {
			return
		}
	}
	roll.mu.Lock()
	if roll.selfBusy || roll.selfErr != "" {
		roll.mu.Unlock()
		return
	}
	roll.selfBusy = true
	roll.mu.Unlock()
	go func() {
		err := func() error {
			if trimV(InstalledCoreVersion()) == trimV(t) {
				return nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			f, err := FetchRelease(ctx, updateCore, t, platform())
			if err != nil {
				return err
			}
			return InstallCore(filepath.Join(updateDir(), f.Name), t)
		}()
		if err == nil {
			err = s.settingService.setString("netCoreTarget", "")
		}
		roll.mu.Lock()
		defer roll.mu.Unlock()
		roll.selfBusy = false
		if err != nil {
			roll.selfErr = err.Error()
			logger.Warning("Xray version change stopped at this server: ", err)
		}
	}()
}

// View is what the panel shows about versions.
func (s *RolloutService) View() (*RolloutView, error) {
	ns, err := s.nodes()
	if err != nil {
		return nil, err
	}
	core, attempt := s.wantCore(), s.attempt()
	auto, _ := s.follow()
	roll.mu.Lock()
	turn, turnKind, selfErr, selfBusy := roll.turnNode, roll.turnKind, roll.selfErr, roll.selfBusy
	handed, started := roll.sent[turn]
	fetching := maps.Clone(roll.fetching)
	roll.mu.Unlock()
	selfUp.mu.Lock()
	phase, selfFile := selfUp.phase, selfUp.file
	selfUp.mu.Unlock()
	v := &RolloutView{Target: s.target(), Core: trimV(core), Panel: config.GetVersion(), Auto: s.Auto(), Member: LoadNodeIdentity() != nil, Nodes: []NodeUpdateView{}}
	self := NodeUpdateView{Name: (&ClusterService{}).SelfName(), Role: (&ClusterService{}).SelfRole(), Online: true,
		Core: InstalledCoreVersion(), Panel: config.GetVersion(), State: "ok"}
	if !v.Member && v.Target == "" {
		v.News = coreNews.newer(v.Core)
	}
	switch {
	case selfErr != "":
		self.State, self.Error = "failed", selfErr
		v.Paused, v.Error = true, self.Name+": "+selfErr
	case phase == "downloading":
		self.State, self.Percent = "downloading", fileArrived(selfFile)*barSent/100
	case phase != "":
		self.State, self.Percent = "installing", barInstalled
	case selfBusy:
		self.State, self.Percent = "installing", barInstalled
		if got := fileArrived(releaseFile(updateCore, core, platform())); got < 100 {
			self.State, self.Percent = "downloading", got*barSent/100
		}
	case trimV(self.Core) != trimV(core):
		self.State = "waiting"
	}
	v.Nodes = append(v.Nodes, self)
	for i := range ns {
		n := &ns[i]
		l := NodeUpdateView{Id: n.Id, Name: n.Name, Role: n.Role, Online: n.online, Core: n.rep.Core, Panel: n.Version, State: "ok"}
		kind := s.needs(n, core, auto)
		want := core
		if kind == updatePanel {
			want = config.GetVersion()
		}
		l.step, l.blocked = kind, panelBlock(n) != ""
		switch {
		case !n.knows:
			l.State = "old"
		case kind == "" && auto && versionLess(n.Version, config.GetVersion()):
			l.State, l.Error = "manual", panelBlock(n)
		case kind == "" && versionLess(n.Version, config.GetVersion()):
			l.State = "behind" // on purpose: only the main panel was updated
		case kind == "":
		case s.failure(n, kind, core, attempt) != "":
			l.State, l.Error = "failed", s.failure(n, kind, core, attempt)
			if !v.Paused {
				v.Paused, v.Error = true, n.Name+": "+l.Error
			}
		case !n.online:
			l.State = "offline"
		case turn == n.Id && turnKind == kind:
			l.State, l.Percent = turnProgress(handed, started)
		case fetching[fileKey(kind, want, n.rep.Platform)]:
			l.State, l.Percent = "preparing", fileArrived(releaseFile(kind, want, n.rep.Platform))*barFetched/100
		default:
			l.State = "waiting"
			if e := roll.fetchError(kind, want, n.rep.Platform); e != "" {
				l.State, l.Error = "preparing", e
			}
		}
		v.Nodes = append(v.Nodes, l)
	}
	return v, nil
}

// serveFile gives a joined server the file it was ordered to install.
func (h *clusterHandler) serveFile(w http.ResponseWriter, r *http.Request) {
	node := h.verifiedNode(w, r)
	if node == nil {
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/v1/file/")
	roll.mu.Lock()
	known := false
	for _, f := range roll.files {
		known = known || f.Name == name
	}
	roll.mu.Unlock()
	if !known || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(filepath.Join(updateDir(), name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// slow links between countries: far more than the server's normal 20 s
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Minute))
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "", time.Time{}, &counted{ReadSeeker: f, node: node.Id, size: st.Size()})
}

// ---------- the joined server's side

type nodeUpdater struct {
	mu   sync.Mutex
	busy string
	last *UpdateResult
}

var updater = &nodeUpdater{}

func (u *nodeUpdater) report() NodeUpdateReport {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.last == nil {
		u.last = loadUpdateResult()
	}
	return NodeUpdateReport{Platform: platform(), Core: InstalledCoreVersion(), PanelBlock: selfUpdateBlock(), Busy: u.busy, Last: u.last}
}

func (u *nodeUpdater) finish(o *UpdateFile, err error) {
	r := UpdateResult{Kind: o.Kind, Version: o.Version, Attempt: o.Attempt}
	if err != nil {
		r.Error = err.Error()
		logger.Warningf("installing %s %s failed: %v", o.Kind, o.Version, err)
	}
	saveUpdateResult(r)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.busy, u.last = "", &r
}

// obey carries out one order from the main panel, in the background.
func (u *nodeUpdater) obey(o *UpdateFile, client *http.Client, base string) {
	if o == nil {
		return
	}
	if !versionRe.MatchString(o.Version) || len(o.SHA256) != 64 || o.Name != filepath.Base(o.Name) || strings.HasPrefix(o.Name, ".") {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.busy != "" {
		return
	}
	if l := u.last; l != nil && l.Error != "" && l.Kind == o.Kind && l.Version == o.Version && l.Attempt == o.Attempt {
		return // failed already; the main panel has to ask again
	}
	if o.Kind == updatePanel && !versionLess(config.GetVersion(), o.Version) {
		return // never backwards
	}
	u.busy = o.Kind
	logger.Infof("the main panel ordered %s %s", o.Kind, o.Version)
	go func() {
		// the heartbeat client gives up after 20 seconds; a file may take longer
		c := &http.Client{Transport: client.Transport, CheckRedirect: client.CheckRedirect}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		dst := filepath.Join(updateDir(), o.Name)
		err := download(ctx, c, base+"/v1/file/"+o.Name, dst, o.SHA256)
		if err != nil {
			err = fmt.Errorf("getting the file from the main panel: %w", err)
		}
		if err == nil {
			switch o.Kind {
			case updateCore:
				err = InstallCore(dst, o.Version)
				os.Remove(dst)
			case updatePanel:
				if err = InstallPanel(dst, o.Version, o.Attempt); err == nil {
					return // this process ends in a moment; busy stays set until then
				}
			default:
				err = errors.New("unknown order")
			}
		}
		u.finish(o, err)
	}()
}

// confirmPanel tells a waiting update script that this version works.
func confirmPanel() {
	if _, err := os.Stat(updateDir()); err == nil {
		_ = os.WriteFile(panelOKFile(), []byte(config.GetVersion()), 0o600)
	}
}
