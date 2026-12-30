package service

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
)

// ---------------------------------------------------------------------------
// Setting up the backup, with a look at everything it will need: the copy, the
// core, the servers in between, and a real connection through it. It happens
// here and not in the page, so the page may be closed. Nothing about it cuts
// anybody off: the main server's own core is not touched.
//
// Every line is a key and its values; the page puts them into words.
// ---------------------------------------------------------------------------

const (
	setupReach = iota + 1
	setupRole
	setupCopy
	setupCore
	setupIran
	setupTry
	setupRest
	setupSteps = setupRest
)

type SetupLine struct {
	At   int64    `json:"at"` // ms
	Key  string   `json:"key"`
	Args []string `json:"args,omitempty"`
	Tone string   `json:"tone,omitempty"` // ok, warn, bad
}

type SetupIran struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"` // "", ok, bad, off, part
}

// SetupState is what the page shows.
type SetupState struct {
	Node    int         `json:"node"`
	Name    string      `json:"name"`
	Mode    string      `json:"mode"`
	Phase   string      `json:"phase"` // "", working, problem, done
	Step    int         `json:"step"`
	Of      int         `json:"of"`
	Problem *SetupLine  `json:"problem,omitempty"`
	Lines   []SetupLine `json:"lines"`
	Iran    []SetupIran `json:"iran"`
	Configs int         `json:"configs"`
	Clients int         `json:"clients"`
	Tried   int         `json:"tried"`   // configs that opened a website through it
	Partial bool        `json:"partial"` // something could not be checked
	Ended   int64       `json:"ended,omitempty"`
}

type mirrorSetup struct {
	mu     sync.Mutex
	st     SetupState
	cancel context.CancelFunc
	copied map[int]time.Time // when a server's copy was last the same as this one's
	told   map[int]toldReport

	check     *mirrorCheck // the user the backup is asked to let in
	checkNode int
	checkEnd  time.Time
}

type toldReport struct {
	at time.Time
	r  *MirrorReport
}

var (
	setupRun  = &mirrorSetup{copied: map[int]time.Time{}, told: map[int]toldReport{}}
	setupPoll = time.Second
	setupLong = 2 * time.Minute // the longest anything may take
	// a port that was just made free is noticed with the backup's next look
	setupNext = mirrorEvery + 2*time.Second
	// ErrNotDirect is what SetupProbe says about an inbound whose links do not
	// lead to the main server's own address, and so not to the backup's.
	ErrNotDirect = errors.New("it does not lead to the backup")
	// SetupProbe makes the outbound of an app that uses a client's config with
	// the backup's address. The subscription server knows how.
	SetupProbe func(in *model.Inbound, client model.Client) (json.RawMessage, error)
	setupTryIt = func(out json.RawMessage) (int64, error) {
		url, err := (&SettingService{}).GetOutboundTestUrl()
		if err != nil || url == "" {
			url = "https://www.gstatic.com/generate_204"
		}
		ms, err := testOutboundJSON(out, url)
		if errors.Is(err, errTestStatus) {
			err = nil // the way there works, which is the question here
		}
		return ms, err
	}
)

// heardOf notes what the backup said with its last question.
func (r *mirrorSetup) heardOf(node int, same bool, rep *MirrorReport) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if same {
		r.copied[node] = time.Now()
	}
	if rep != nil {
		r.told[node] = toldReport{time.Now(), rep}
	}
}

func (r *mirrorSetup) copiedAt(node int) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.copied[node]
}

// reportOf is the newest report of the backup: with its last question for
// news, or with its last heartbeat.
func (r *mirrorSetup) reportOf(n *model.Node) (*MirrorReport, time.Time) {
	r.mu.Lock()
	t := r.told[n.Id]
	r.mu.Unlock()
	if seen := time.Unix(n.LastSeen, 0); seen.Before(t.at) {
		return t.r, t.at
	}
	var info struct {
		Mirror *MirrorReport `json:"mirror"`
	}
	_ = json.Unmarshal([]byte(n.Info), &info)
	return info.Mirror, time.Unix(n.LastSeen, 0)
}

// MirrorSetup is a copy for the page.
func (s *ClusterService) MirrorSetup() SetupState {
	setupRun.mu.Lock()
	defer setupRun.mu.Unlock()
	st := setupRun.st
	st.Of = setupSteps
	st.Lines, st.Iran = append([]SetupLine{}, st.Lines...), append([]SetupIran{}, st.Iran...)
	return st
}

// StartMirrorSetup makes a server the backup and looks at it, or only looks at
// it if it is the backup already. After a problem it goes on where it stopped.
func (s *ClusterService) StartMirrorSetup(id int, mode string) error {
	if LoadNodeIdentity() != nil {
		return ErrNodeUnknown
	}
	var n model.Node
	if database.GetDB().Where("id = ? AND status = ?", id, "active").First(&n).Error != nil {
		return ErrNodeUnknown
	}
	if n.Role == "entry" {
		return ErrMirrorRole
	}
	if m := mirrorNode(); m != nil && m.Id != id {
		return ErrMirrorOne
	}
	if n.Mirror != "" {
		mode = n.Mirror
	} else if mode != mirrorLive {
		mode = mirrorSleep
	}
	r := setupRun
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.st.Phase == "working" {
		return nil // one at a time; the page shows it
	}
	from := setupReach
	if r.st.Phase == "problem" && r.st.Node == id && n.Mirror != "" {
		from = min(r.st.Step, setupCore) // it went back to sleep when the problem came up
	} else {
		r.st = SetupState{Node: id, Lines: []SetupLine{}, Iran: []SetupIran{}}
	}
	r.st.Name, r.st.Mode, r.st.Phase, r.st.Step, r.st.Problem, r.st.Ended, r.st.Partial = n.Name, mode, "working", from, nil, 0, false
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go r.run(ctx, id, mode, from)
	return nil
}

// stopMirrorSetup ends it, for a backup that is switched off meanwhile.
func stopMirrorSetup() {
	setupRun.mu.Lock()
	defer setupRun.mu.Unlock()
	if setupRun.cancel != nil {
		setupRun.cancel()
	}
	setupRun.st = SetupState{}
}

func (r *mirrorSetup) say(ctx context.Context, tone, key string, args ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if tone == "warn" {
		r.st.Partial = true
	}
	r.st.Lines = append(r.st.Lines, SetupLine{At: time.Now().UnixMilli(), Key: key, Args: args, Tone: tone})
	if n := len(r.st.Lines); n > 200 {
		r.st.Lines = r.st.Lines[n-200:]
	}
}

func (r *mirrorSetup) with(f func(*SetupState)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f(&r.st)
}

type setupProblem struct {
	key  string
	args []string
}

func (p *setupProblem) Error() string { return p.key + " " + strings.Join(p.args, " ") }

func problem(key string, args ...string) error { return &setupProblem{key, args} }

func (r *mirrorSetup) run(ctx context.Context, id int, mode string, from int) {
	x := &setupWork{r: r, ctx: ctx, id: id, mode: mode, through: map[string]bool{}}
	defer x.rest()
	steps := map[int]func() error{setupReach: x.reach, setupRole: x.role, setupCopy: x.copy, setupCore: x.core, setupIran: x.iran, setupTry: x.try, setupRest: x.sleep}
	for step := from; step <= setupSteps; step++ {
		r.with(func(s *SetupState) {
			if ctx.Err() == nil {
				s.Step = step
			}
		})
		if err := steps[step](); err != nil {
			x.fail(err)
			return
		}
	}
	r.mu.Lock()
	partial := r.st.Partial
	r.mu.Unlock()
	if partial {
		r.say(ctx, "warn", "readyPart") // never more than was seen
	} else {
		r.say(ctx, "ok", "ready")
	}
	r.with(func(s *SetupState) {
		if ctx.Err() == nil {
			s.Phase, s.Ended = "done", time.Now().UnixMilli()
		}
	})
}

type setupWork struct {
	r       *mirrorSetup
	ctx     context.Context
	id      int
	mode    string
	name    string
	through map[string]bool // ports of inbounds that answered an entry server
	woke    bool            // by this, so this lets it sleep again
}

func (x *setupWork) fail(err error) {
	p, ok := err.(*setupProblem)
	if !ok {
		p = &setupProblem{"raw", []string{err.Error()}}
	}
	line := SetupLine{At: time.Now().UnixMilli(), Key: p.key, Args: p.args, Tone: "bad"}
	x.r.with(func(s *SetupState) {
		if x.ctx.Err() != nil {
			return
		}
		s.Lines = append(s.Lines, line)
		s.Problem, s.Phase, s.Ended = &line, "problem", line.At
	})
	logger.Info("backup setup: ", err)
}

// until looks again and again. look returns true when it is there; a problem
// ends it at once, and the time runs out with late.
func (x *setupWork) until(wait time.Duration, late error, look func(*model.Node, *MirrorReport, time.Time) (bool, error)) error {
	end := time.Now().Add(wait)
	for {
		var n model.Node
		if err := database.GetDB().Where("id = ? AND status = ?", x.id, "active").First(&n).Error; err != nil {
			return problem("gone")
		}
		x.name = n.Name
		rep, at := x.r.reportOf(&n)
		if ok, err := look(&n, rep, at); ok || err != nil {
			return err
		}
		if time.Now().After(end) {
			return late
		}
		select {
		case <-x.ctx.Done():
			return x.ctx.Err()
		case <-time.After(setupPoll):
		}
	}
}

func (x *setupWork) reach() error {
	x.r.say(x.ctx, "", "reaching")
	return x.until(setupLong, problem("noReach"), func(n *model.Node, rep *MirrorReport, _ time.Time) (bool, error) {
		if time.Since(time.Unix(n.LastSeen, 0)) > 70*time.Second {
			return false, nil
		}
		if rep == nil {
			return false, problem("old")
		}
		var gre int64
		database.GetDB().Model(&model.CtlLink{}).Where("node_id = ?", n.Id).Count(&gre)
		if gre > 0 {
			x.r.say(x.ctx, "", "reachedGre")
		} else {
			x.r.say(x.ctx, "", "reached")
		}
		return true, nil
	})
}

func (x *setupWork) role() error {
	var n model.Node
	if database.GetDB().First(&n, x.id).Error != nil {
		return problem("gone")
	}
	if n.Mirror == "" {
		if err := (&ClusterService{}).SetMirror(x.id, x.mode); err != nil {
			return err
		}
	}
	return x.until(setupLong, problem("noRole"), func(n *model.Node, rep *MirrorReport, _ time.Time) (bool, error) {
		if n.Mirror == "" {
			return false, problem("switchedOff")
		}
		if rep != nil && rep.Problem == "hasNodes" {
			return false, problem("hasNodes")
		}
		if rep == nil || rep.Mode != n.Mirror {
			return false, nil
		}
		x.r.say(x.ctx, "", "isBackup")
		return true, nil
	})
}

func (x *setupWork) copy() error {
	var ins, cl int64
	var links int
	start := time.Now()
	if err := x.until(setupLong, problem("noCopy"), func(n *model.Node, rep *MirrorReport, _ time.Time) (bool, error) {
		if n.Mirror == "" {
			return false, problem("switchedOff")
		}
		if !x.r.copiedAt(n.Id).After(start) {
			if rep != nil && rep.Problem != "" && time.Since(start) > setupLong/2 {
				return false, problem("raw", rep.Problem)
			}
			return false, nil
		}
		db := database.GetDB()
		db.Model(&model.Inbound{}).Count(&ins)
		db.Table("client_traffics").Count(&cl)
		if c, _, err := makeCopy(n); err == nil {
			links = len(c.Files)
		}
		return true, nil
	}); err != nil {
		return err
	}
	x.r.with(func(s *SetupState) { s.Configs, s.Clients = int(ins), int(cl) })
	x.r.say(x.ctx, "", "copied", strconv.FormatInt(ins, 10), strconv.FormatInt(cl, 10))
	if links > 0 {
		x.r.say(x.ctx, "", "certs", strconv.Itoa(links))
	}
	return nil
}

func (x *setupWork) core() error {
	db := database.GetDB()
	var n model.Node
	if db.First(&n, x.id).Error != nil {
		return problem("gone")
	}
	x.r.say(x.ctx, "", "coreStart")
	if n.Mirror == mirrorSleep && !n.MirrorWake {
		x.woke = true
		if err := (&SettingService{}).setString("mirrorSetupWoke", strconv.Itoa(x.id)); err != nil {
			return err
		}
		if err := (&ClusterService{}).wakeMirror(x.id, true); err != nil {
			return err
		}
	}
	start := time.Now()
	var left []string
	var since time.Time // it runs, but not everything
	err := x.until(setupLong, problem("coreDown", ""), func(n *model.Node, rep *MirrorReport, at time.Time) (bool, error) {
		if n.Mirror == "" {
			return false, problem("switchedOff")
		}
		if rep == nil || !at.After(start) || !rep.Awake {
			return false, nil
		}
		left = rep.Left
		if rep.Core != nil && !*rep.Core {
			if rep.CoreErr != "" && time.Since(start) > setupLong/3 {
				return false, problem("coreDown", rep.CoreErr)
			}
			return false, nil
		}
		for _, l := range left {
			if port, why, _ := strings.Cut(l, " "); why == "busy" {
				if !at.After(start.Add(setupNext)) {
					return false, nil
				}
				if who := rep.Busy[port]; who != "" {
					return false, problem("busyBy", port, who)
				}
				return false, problem("busy", port)
			}
		}
		if len(left) == 0 {
			return true, nil
		}
		// addresses of its tunnels come up a little later
		if since.IsZero() {
			since = time.Now()
		}
		return time.Since(since) > setupLong/2, nil
	})
	if err != nil {
		return err
	}
	x.r.say(x.ctx, "", "coreRuns")
	for _, l := range left {
		port, _, _ := strings.Cut(l, " ")
		x.r.say(x.ctx, "warn", "leftOut", port)
	}
	var ports []string
	var ins []model.Inbound
	db.Where("enable = ?", true).Order("port").Find(&ins)
	for _, in := range ins {
		p := strconv.Itoa(in.Port)
		if !slices.ContainsFunc(left, func(l string) bool { return strings.HasPrefix(l, p+" ") }) && !slices.Contains(ports, p) {
			ports = append(ports, p)
		}
	}
	if len(ports) > 0 {
		x.r.say(x.ctx, "", "ports", strings.Join(ports, ", "))
	}
	return nil
}

// setupRoute is a route that has to work through the backup as well.
type setupRoute struct {
	RelaySpec
	issue string // it does not even work on the main server
	why   string // what is missing: noReport, noTunnel, noService, noListen
}

// routesToCheck are the routes that lead to the main server, by entry.
func routesToCheck() ([]model.Node, map[int][]setupRoute, error) {
	db := database.GetDB()
	var entries []model.Node
	if err := db.Where("status = ? AND id IN (SELECT entry_node FROM relays WHERE exit_node = 0 AND enable = ?)", "active", true).Order("id").Find(&entries).Error; err != nil {
		return nil, nil, err
	}
	rs := &RelayService{}
	list, err := rs.List()
	if err != nil {
		return nil, nil, err
	}
	need := map[int][]setupRoute{}
	for _, e := range entries {
		specs, err := rs.SpecsFor(e.Id)
		if err != nil {
			return nil, nil, err
		}
		for _, r := range list {
			if r.EntryNode != e.Id || r.ExitNode != 0 || !r.Enable {
				continue
			}
			sp := RelaySpec{ID: r.Id, Listen: r.ListenPort}
			if i := slices.IndexFunc(specs, func(s RelaySpec) bool { return s.ID == r.Id }); i >= 0 {
				sp = specs[i]
			}
			need[e.Id] = append(need[e.Id], setupRoute{RelaySpec: sp, issue: r.Issue})
		}
	}
	return slices.DeleteFunc(entries, func(e model.Node) bool { return len(need[e.Id]) == 0 }), need, nil
}

// look compares a route with what its entry says about it. Only an answer of
// the service itself counts: the backup is awake now, and a tunnel that is up
// says nothing about what is behind it.
func (r *setupRoute) look(st []RelayStatus) (mainOK bool) {
	i := slices.IndexFunc(st, func(s RelayStatus) bool { return s.ID == r.ID && s.Listen == r.Listen && s.HasBackup })
	switch {
	case r.Backup.Target == "": // it leads somewhere of its own, or its tunnel is not made yet
		r.why = "noBackup"
		return true
	case i < 0 || st[i].BackupTo != "" && st[i].BackupTo != r.Backup.Target:
		r.why = "noReport"
		return true
	case st[i].BackupOK && !st[i].Listening: // the way is there, but nobody can enter it
		r.why = "noListen"
	case st[i].BackupOK:
		r.why = ""
	case r.Backup.Pair > 0 && !st[i].BackupUp:
		r.why = "noTunnel"
	default:
		r.why = "noService"
	}
	return st[i].MainOK
}

// iran waits until every route of every entry server gets an answer from the
// backup.
func (x *setupWork) iran() error {
	db := database.GetDB()
	entries, need, err := routesToCheck()
	if err != nil {
		return err
	}
	list := []SetupIran{}
	for _, e := range entries {
		list = append(list, SetupIran{ID: e.Id, Name: e.Name})
	}
	x.r.with(func(s *SetupState) { s.Iran = append([]SetupIran{}, list...) })
	if len(list) == 0 {
		x.r.say(x.ctx, "", "noIran")
		return nil
	}
	start := time.Now()
	set := func(i int, state string) {
		list[i].State = state
		x.r.with(func(s *SetupState) { s.Iran = append([]SetupIran{}, list...) })
	}
	mainOK := map[int]bool{}
	for {
		open := false
		for i := range list {
			var e model.Node
			if list[i].State != "" || db.First(&e, list[i].ID).Error != nil {
				continue
			}
			open = true
			if time.Since(time.Unix(e.LastSeen, 0)) > 70*time.Second {
				if time.Since(start) > setupLong/3 {
					set(i, "off")
					x.r.say(x.ctx, "warn", "iranOff", e.Name)
				}
				continue
			}
			var info struct {
				Relays []RelayStatus `json:"relays"`
			}
			if e.LastSeen <= start.Unix() || json.Unmarshal([]byte(e.Info), &info) != nil {
				continue
			}
			rs, all := need[e.Id], true
			for k := range rs {
				mainOK[rs[k].ID] = rs[k].look(info.Relays)
				all = all && (rs[k].why == "" || rs[k].why == "noBackup")
			}
			if all {
				x.answered(rs)
				state := "ok"
				for _, r := range rs {
					if r.why != "" { // waiting changes nothing about that
						state = "part"
						x.r.say(x.ctx, "warn", r.why, e.Name, strconv.Itoa(r.Listen))
					}
				}
				if set(i, state); state == "ok" {
					x.r.say(x.ctx, "", "iranOk", e.Name, strconv.Itoa(len(rs)))
				}
			}
		}
		if !open {
			return nil
		}
		if time.Since(start) > setupLong {
			break
		}
		select {
		case <-x.ctx.Done():
			return x.ctx.Err()
		case <-time.After(setupPoll):
		}
	}
	bad := []string{}
	for i := range list {
		if list[i].State != "" {
			continue
		}
		state := "part"
		for _, r := range need[list[i].ID] {
			port := strconv.Itoa(r.Listen)
			main, reported := mainOK[r.ID]
			if !reported {
				r.why = "noReport"
			}
			switch {
			case r.why == "":
			case reported && r.issue != "" && !main: // nothing the backup could do about it
				x.r.say(x.ctx, "warn", "noMain", list[i].Name, port)
			case r.why == "noListen" || r.why == "noBackup": // nor about these
				x.r.say(x.ctx, "warn", r.why, list[i].Name, port)
			default:
				x.r.say(x.ctx, "warn", r.why, list[i].Name, port)
				state = "bad"
			}
		}
		x.answered(need[list[i].ID])
		if set(i, state); state == "bad" {
			bad = append(bad, list[i].Name)
		}
	}
	if len(bad) > 0 {
		return problem("iranNo", strings.Join(bad, ", "))
	}
	return nil
}

// setupMost is more inbounds than anybody has; setupTime is for all of them.
const (
	setupMost = 40
	setupTime = 4 * time.Minute
)

// answered notes the inbounds behind routes that were seen to work.
func (x *setupWork) answered(rs []setupRoute) {
	for _, r := range rs {
		if _, port, _ := net.SplitHostPort(r.Target); r.why == "" {
			x.through[port] = true
		}
	}
}

// try opens a website through the backup the way an app would, once for every
// inbound people reach directly, as a user that exists for this only. What was
// neither tried nor answered an entry server is named: ready means everything.
func (x *setupWork) try() error {
	db := database.GetDB()
	var all []*model.Inbound
	if err := db.Where("enable = ?", true).Order("id").Find(&all).Error; err != nil {
		return err
	}
	rest := []string{}
	skip := func(in *model.Inbound) {
		if !x.through[strconv.Itoa(in.Port)] {
			rest = append(rest, inboundName(in))
		}
	}
	end := func(why string) error {
		if why != "" {
			x.r.say(x.ctx, "warn", why)
		}
		if len(rest) > 0 {
			x.r.say(x.ctx, "warn", "tryRest", strings.Join(rest, ", "))
		}
		return nil
	}
	c := newCheck(all)
	ins := []*model.Inbound{}
	for _, in := range all {
		_, can := c.Clients[in.Tag]
		ip := net.ParseIP(strings.TrimSpace(in.Listen))
		// only reached over a tunnel, or from inside
		hidden := in.Listen != "" && (ip == nil || !ip.IsUnspecified() && !isLocalIP(ip) || ip.IsPrivate() || ip.IsLoopback())
		if !can || hidden || len(ins) == setupMost {
			skip(in)
			delete(c.Clients, in.Tag)
			continue
		}
		ins = append(ins, in)
	}
	if len(ins) == 0 {
		return end("tryNone")
	}
	none := func(why string) error {
		for _, in := range ins {
			skip(in)
		}
		return end(why)
	}
	var n model.Node
	if SetupProbe == nil || db.First(&n, x.id).Error != nil {
		return none("tryNone")
	}
	if rep, _ := x.r.reportOf(&n); rep == nil || rep.Check == nil { // it does not know how to let such a user in
		return none("tryOld")
	}
	x.r.say(x.ctx, "", "tryUser")
	x.r.setCheck(x.id, c)
	defer x.r.setCheck(0, nil)
	var let []string
	late := errors.New("late")
	if err := x.until(min(setupLong, checkFor/2), late, func(_ *model.Node, rep *MirrorReport, _ time.Time) (bool, error) {
		if rep != nil && rep.CheckOf == c.Name && len(rep.Check) > 0 {
			let = rep.Check
			return true, nil
		}
		return false, nil
	}); err == late {
		return none("tryNone")
	} else if err != nil {
		return err
	}
	tried, worked, last, start := 0, 0, "", time.Now()
	for _, in := range ins {
		if x.ctx.Err() != nil {
			return x.ctx.Err()
		}
		name := inboundName(in)
		if time.Since(start) > setupTime {
			skip(in)
			continue
		}
		if !slices.Contains(let, in.Tag) {
			x.r.say(x.ctx, "warn", "tryCannot", name)
			continue
		}
		out, err := SetupProbe(in, c.Clients[in.Tag])
		if errors.Is(err, ErrNotDirect) {
			skip(in) // people come to it through another server
			continue
		}
		if err != nil || out == nil {
			x.r.say(x.ctx, "warn", "tryCannot", name)
			logger.Info("backup setup: ", name, ": ", err)
			continue
		}
		x.r.setCheck(x.id, c) // its time begins again: there may be many of them
		x.r.say(x.ctx, "", "trying", name)
		ms, err := setupTryIt(out)
		if err != nil && !errors.Is(err, errTestCore) { // once more: the first connection may meet a core that is just starting
			ms, err = setupTryIt(out)
		}
		if errors.Is(err, errTestCore) {
			x.r.say(x.ctx, "warn", "tryCannot", name)
			logger.Info("backup setup: ", name, ": ", err)
			continue
		}
		tried++
		if err != nil {
			last = name
			x.r.say(x.ctx, "warn", "tryNo", name)
			logger.Info("backup setup: ", name, ": ", err)
			continue
		}
		worked++
		x.r.say(x.ctx, "ok", "tryOk", name, strconv.FormatInt(ms, 10))
	}
	x.r.with(func(s *SetupState) { s.Tried = worked })
	if tried > 0 && worked == 0 {
		return problem("tryAll", last)
	}
	if tried == 0 {
		return end("tryNone")
	}
	return end("")
}

func inboundName(in *model.Inbound) string {
	if in.Remark != "" {
		return in.Remark
	}
	return strconv.Itoa(in.Port)
}

func (x *setupWork) sleep() error {
	if x.mode == mirrorLive {
		x.r.say(x.ctx, "", "live")
		return nil
	}
	if !x.woke {
		x.r.say(x.ctx, "", "stays")
		return nil
	}
	start := time.Now()
	x.rest()
	late := errors.New("late")
	stays, needed := false, false
	err := x.until(setupLong, late, func(n *model.Node, rep *MirrorReport, at time.Time) (bool, error) {
		stays = n.MirrorWake // the admin wants it awake since
		// it was awake for the users of an outage before this, and still is
		needed = rep != nil && at.After(start) && rep.Awake && (rep.Why == "lost" || rep.Why == "entry")
		return stays || needed || rep != nil && at.After(start) && !rep.Awake, nil
	})
	switch {
	case err == late: // somebody may be using it
		x.r.say(x.ctx, "warn", "sleepLater")
	case err != nil:
		return err
	case needed:
		x.r.say(x.ctx, "", "needed")
	case stays:
		x.r.say(x.ctx, "", "stays")
	default:
		x.r.say(x.ctx, "", "asleep")
	}
	return nil
}

// rest lets the backup sleep again if this woke it.
func (x *setupWork) rest() {
	if x.woke {
		x.woke = false
		EndBrokenSetup()
	}
}

// EndBrokenSetup lets it sleep, also when this panel was restarted in the
// middle of a setup.
func EndBrokenSetup() {
	set := &SettingService{}
	v, _ := set.getString("mirrorSetupWoke")
	id, _ := strconv.Atoi(v)
	if id == 0 {
		return
	}
	if err := (&ClusterService{}).wakeMirror(id, false); err != nil {
		logger.Warning("backup setup: ", err)
		return
	}
	_ = set.setString("mirrorSetupWoke", "")
}
