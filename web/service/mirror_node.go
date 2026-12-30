package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/xray"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The backup's side. The copy goes into this server's own database, in place
// of what was there; that is set aside first and comes back when this server
// stops being the backup.

const (
	mirrorEvery  = 12 * time.Second
	mirrorLostIn = 50 * time.Second // the main panel is silent this long: take its users
	mirrorCalm   = 10 * time.Minute // it has been back this long: sleep again
	mirrorBatch  = 3000
	ownCopy      = "before-backup.db"
)

// MirrorReport is what the backup tells about itself.
type MirrorReport struct {
	Mode    string            `json:"mode"`
	At      int64             `json:"at,omitempty"` // the copy was last found up to date
	Awake   bool              `json:"awake"`
	Why     string            `json:"why,omitempty"`   // lost, entry, asked
	Since   int64             `json:"since,omitempty"` // awake since
	People  int               `json:"people"`
	Online  int               `json:"online"`
	Lost    bool              `json:"lost,omitempty"` // the main server does not answer
	Left    []string          `json:"left,omitempty"` // inbounds it cannot run, with the reason: "443 busy"
	Problem string            `json:"problem,omitempty"`
	Core    *bool             `json:"core,omitempty"` // Xray runs
	CoreErr string            `json:"coreErr,omitempty"`
	Busy    map[string]string `json:"busy,omitempty"` // who has the ports in Left
	Check   []string          `json:"check"`          // inbounds that let the user of the setup in; null from versions that cannot
	CheckOf string            `json:"checkOf,omitempty"`
	Serves  bool              `json:"serves,omitempty"` // knows how to serve instead of the main server
	Hands   bool              `json:"hands,omitempty"`  // and how to become it
	Hand    *handReport       `json:"hand,omitempty"`
}

// MirrorMode is "live", "sleep" or "" when this server is no backup.
func MirrorMode() string {
	m, _ := (&SettingService{}).getString("nodeMirror")
	return m
}

// MirrorOn reports whether this server is a backup.
func MirrorOn() bool { return LoadNodeIdentity() != nil && MirrorMode() != "" }

// MirrorAsleep reports whether the core has to stay off here.
func MirrorAsleep() bool {
	return MirrorMode() == mirrorSleep && LoadNodeIdentity() != nil && !mirrorAgent.isAwake()
}

type mirrorNodeState struct {
	mu        sync.Mutex
	client    *http.Client
	url       string
	cancel    context.CancelFunc
	done      chan struct{}
	lastOK    time.Time // the main panel answered
	backAt    time.Time // since when it answers without a break
	atHash    time.Time
	awake     bool
	why       string
	since     time.Time
	asked     time.Time    // an entry wants this server until then
	order     bool         // the main panel wants it awake
	check     *mirrorCheck // a user of the setup, not one of the clients
	checkGone []*mirrorCheck
	checkEnd  time.Time
	checkIn   []string // the inbounds that let it in
	left      []string
	busy      map[string]string
	problem   string
	looking   sync.Mutex // one decision at a time
}

var mirrorAgent = &mirrorNodeState{}

func init() { onWake = mirrorAgent.wakeUp }

func (m *mirrorNodeState) isAwake() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.awake
}

// lost reports whether the main panel is silent, so that links name this server first.
func (m *mirrorNodeState) lost() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return time.Since(m.lastOK) > mirrorLostIn
}

func (m *mirrorNodeState) report() *MirrorReport {
	mode := MirrorMode()
	r := &MirrorReport{Mode: mode, Serves: true, Hands: true, Hand: ownDoor.report()}
	if mode == "" {
		return r
	}
	var n int64
	database.GetDB().Model(&xray.ClientTraffic{}).Where("enable = ?", true).Count(&n)
	m.mu.Lock()
	defer m.mu.Unlock()
	runs := (&XrayService{}).IsXrayRunning()
	if r.Core = &runs; !runs {
		r.CoreErr = truncateRunes((&XrayService{}).GetXrayResult(), 300)
	}
	r.Busy, r.Check = m.busy, append([]string{}, m.checkIn...)
	if m.check != nil {
		r.CheckOf = m.check.Name
	}
	r.People, r.Awake, r.Why, r.Left, r.Problem = int(n), m.awake || mode == mirrorLive, m.why, m.left, m.problem
	r.Online, r.Lost = len(GetOnlineUsersCache()), !m.lastOK.IsZero() && time.Since(m.lastOK) > mirrorLostIn
	if !m.atHash.IsZero() {
		r.At = m.atHash.Unix()
	}
	if m.awake {
		r.Since = m.since.Unix()
	}
	return r
}

// follow does what the main panel says about being a backup. nil says nothing.
func (m *mirrorNodeState) follow(mode *string, client *http.Client, base string) {
	if mode != nil && *mode != MirrorMode() {
		if *mode == "" {
			m.stop()
			if err := endMirror(true); err != nil {
				logger.Warning("backup: ", err)
				return
			}
		} else if err := beginMirror(*mode); err != nil {
			m.mu.Lock()
			m.problem = err.Error()
			m.mu.Unlock()
			return
		}
	}
	m.start(client, base)
}

// start keeps the copy up to date while this server is a backup.
func (m *mirrorNodeState) start(client *http.Client, base string) {
	if !MirrorOn() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.client, m.url = client, base+"/v1/mirror"
	if m.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel, m.done = cancel, make(chan struct{})
	if m.lastOK.IsZero() {
		m.lastOK = time.Now() // silence counts from now on
		if at := handDrains(); !at.IsZero() && !m.awake {
			m.awake, m.why, m.since, m.backAt = true, "handover", at, at // those who are here leave by themselves
		}
	}
	go m.run(ctx, m.done)
}

func (m *mirrorNodeState) stop() {
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.cancel = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (m *mirrorNodeState) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	for {
		more, err := m.sync(ctx)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errTook) {
			go func() { // it waits for this one to end
				StopNodeAgent()
				if err := FinishHandover(); err != nil {
					logger.Error("handover: ", err) // again at the next start
				}
				restartPanel()
			}()
			return
		}
		now := time.Now()
		m.mu.Lock()
		if err == nil {
			m.lastOK, m.problem = now, ""
			if m.backAt.IsZero() {
				m.backAt = now
			}
		} else {
			m.backAt = time.Time{}
			logger.Debug("backup: ", err)
		}
		m.mu.Unlock()
		m.look(ctx, now)
		if err != nil {
			m.checkUsers(nil, false)
		}
		if more {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(mirrorEvery):
		}
	}
}

// look decides whether a sleeping backup has to be awake.
func (m *mirrorNodeState) look(ctx context.Context, now time.Time) {
	m.looking.Lock()
	defer m.looking.Unlock()
	lost := m.lost()
	if lost && !m.isAwake() && !online(ctx) {
		return // it is this server that has no internet
	}
	busy := slices.ContainsFunc(GetOnlineUsersCache(), func(u xray.OnlineUserInfo) bool { return !u.Idle }) // a sleeping phone does not notice
	m.mu.Lock()
	want, why := m.awake, m.why
	switch {
	case lost:
		want, why = true, "lost"
	case now.Before(m.asked):
		want, why = true, "entry"
	case m.order:
		// a wish to have it awake does not replace the need that woke it: when the
		// wish ends, its users still get their time
		if want = true; !m.awake {
			why = "asked"
		}
	case m.awake && !m.backAt.IsZero():
		// nobody is sent away while the other server has only just come back,
		// and the last ones get some time to leave by themselves
		calm := now.Sub(m.backAt)
		if m.asked.After(m.backAt) {
			calm = now.Sub(m.asked)
		}
		if calm > mirrorCalm && (!busy || calm > 6*mirrorCalm) || m.why == "asked" {
			want, why = false, ""
		}
	}
	changed := want != m.awake
	if changed && want {
		m.since = now
	}
	m.awake, m.why = want, why
	m.mu.Unlock()
	sleep := MirrorMode() == mirrorSleep
	if changed && sleep {
		if want {
			logger.Warning("backup: taking the main server's users now (", why, ")")
		} else {
			logger.Info("backup: the main server has its users back; sleeping again")
		}
	}
	(&XrayService{}).followMirror(changed && sleep)
}

// online tells this server's own trouble from the main one's.
var online = func(ctx context.Context) bool {
	for _, a := range []string{"1.1.1.1:443", "8.8.8.8:443", "9.9.9.9:443"} {
		c, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", a)
		if err == nil {
			c.Close()
			return true
		}
	}
	return false
}

// wakeUp is an entry asking: it does not reach the main server any more.
func (m *mirrorNodeState) wakeUp(d time.Duration) bool {
	if !MirrorOn() {
		return false
	}
	m.mu.Lock()
	m.asked = time.Now().Add(d)
	now := !m.awake
	m.mu.Unlock()
	if now {
		go m.look(context.Background(), time.Now()) // at once: people are waiting
	}
	return true
}

// sync asks for news and tells what was used here. more: there is more to tell.
func (m *mirrorNodeState) sync(ctx context.Context) (more bool, err error) {
	set := &SettingService{}
	seq, usage, more, err := pendingUsage()
	if err != nil {
		return false, err
	}
	hash, _ := set.getString("mirrorHash")
	notes, err := notesForMain(database.GetDB(), noteBatch)
	if err != nil {
		return false, err
	}
	req := mirrorRequest{Hash: hash, Seq: seq, Usage: usage, Online: []string{}, Notes: notes, Report: m.report(), Now: time.Now().UnixMilli(), IPs: allowedHere()}
	for _, u := range OnlineNow() {
		req.Online = append(req.Online, u.Email)
	}
	m.mu.Lock()
	client, url := m.client, m.url
	m.mu.Unlock()
	b, _ := json.Marshal(req)
	ctx2, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx2, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return false, err
	}
	resp, err := client.Do(r)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("the main panel answered %d", resp.StatusCode)
	}
	var out mirrorResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&out); err != nil {
		return false, err
	}
	if out.Mode == "" {
		return false, nil // the next heartbeat ends it
	}
	m.mu.Lock()
	m.order = out.Wake
	m.mu.Unlock()
	setAllowedThere(out.IPs)
	// what was withdrawn goes at once; what is new comes with the copy it belongs to
	if err := withdrawGrants(out.Grants); err != nil {
		return false, err
	}
	if err := notesTaken(notes, out.Notes); err != nil {
		return false, err
	}
	more = more || len(notes) == noteBatch && len(out.Notes) > 0
	if out.Copy != nil {
		if err := applyCopy(out.Copy, out.Hash, func(tx *gorm.DB) error { return keepGrantsTx(tx, out.Grants, time.Now()) }); err != nil {
			m.mu.Lock()
			m.problem = err.Error()
			m.mu.Unlock()
			return false, err
		}
		logger.Info("backup: the copy is up to date")
	} else if out.Hash == hash {
		if err := keepGrants(out.Grants, time.Now()); err != nil {
			return false, err
		}
	}
	if out.Seq == 0 && out.Last >= seq && seq > 0 {
		if err := numberAbove(out.Last); err != nil {
			return false, err
		}
		more = true
	}
	if err := applyTotals(out.Seq, out.Totals); err != nil {
		return false, err
	}
	m.mu.Lock()
	m.atHash = time.Now()
	m.mu.Unlock()
	m.checkUsers(out.Check, true)
	if err := ownDoor.obey(out.Hand); err != nil {
		return false, err
	}
	if out.Hand != nil { // it is waiting: at once, and then every two seconds
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
		more = true
	}
	return more, nil
}

// ---------- usage ----------

// keepUsage notes what the core here counted, in the transaction that adds it
// to the clients. It stays noted until the main panel has it.
func keepUsage(tx *gorm.DB, ins []*xray.Traffic, cl []*xray.ClientTraffic) error {
	if !notesUse(tx) {
		return nil
	}
	type owner struct {
		Id   int
		Name string
		Term int64
	}
	who := map[string]owner{}
	owners := func(q *gorm.DB) error {
		var rows []owner
		err := q.Scan(&rows).Error
		clear(who)
		for _, r := range rows {
			who[r.Name] = r
		}
		return err
	}
	rows, now := []model.MirrorUsage{}, time.Now().UnixMilli()
	add := func(kind, name string, up, down int64) {
		r := model.MirrorUsage{Name: name, Up: up, Down: down, Since: now}
		if w, ok := who[name]; ok {
			r.RowId, r.Term = w.Id, w.Term
		}
		r.Key = usageKey(kind+name, r.RowId, r.Term)
		rows = append(rows, r)
	}
	if err := owners(tx.Model(&model.Inbound{}).Select("id", "tag AS name", "0 AS term")); err != nil {
		return err
	}
	for _, t := range ins {
		if t.IsInbound && t.Up+t.Down > 0 {
			add("i:", t.Tag, t.Up, t.Down)
		}
	}
	if err := owners(tx.Model(&xray.ClientTraffic{}).Select("id", "email AS name", "term")); err != nil {
		return err
	}
	for _, t := range cl {
		if t.Up+t.Down > 0 {
			add("c:", t.Email, t.Up, t.Down)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "key"}},
		DoUpdates: clause.Assignments(map[string]any{"up": gorm.Expr("up + excluded.up"), "down": gorm.Expr("down + excluded.down")})}).
		CreateInBatches(rows, 200).Error
}

// usageKey is one owner and one term, whatever the name says.
func usageKey(name string, id int, term int64) string {
	if id == 0 {
		return name
	}
	return fmt.Sprintf("%s#%d#%d", name[:1], id, term)
}

type sentUsage struct {
	Seq   int64                  `json:"seq"`
	Usage map[string]mirrorCount `json:"usage"`
}

// pendingUsage is the report to send: the last one again if it was never
// confirmed, so that nothing is counted twice or lost.
func pendingUsage() (int64, map[string]mirrorCount, bool, error) {
	set := &SettingService{}
	if v, _ := set.getString("mirrorSent"); v != "" {
		var s sentUsage
		if json.Unmarshal([]byte(v), &s) == nil && s.Seq > 0 {
			return s.Seq, s.Usage, false, nil
		}
	}
	var rows []model.MirrorUsage
	if err := database.GetDB().Order("key").Limit(mirrorBatch).Find(&rows).Error; err != nil || len(rows) == 0 {
		return 0, nil, false, err
	}
	// always above the last one, also when the clock went back
	last, _ := set.getInt64("mirrorSeq")
	s := sentUsage{Seq: max(time.Now().UnixMilli(), last+1), Usage: map[string]mirrorCount{}}
	more := len(rows) == mirrorBatch
	for _, r := range rows {
		name := r.Key
		if r.RowId > 0 {
			name = r.Key[:1] + ":" + r.Name
		}
		if _, ok := s.Usage[name]; ok {
			more = true // two of one name: the other goes with the next report
			continue
		}
		s.Usage[name] = mirrorCount{Up: r.Up, Down: r.Down, Id: r.RowId, Term: r.Term, Since: r.Since}
	}
	b, _ := json.Marshal(s)
	return s.Seq, s.Usage, more, writeTx(func(tx *gorm.DB) error {
		return errors.Join(saveSettingTx(tx, "mirrorSent", string(b)), saveSettingTx(tx, "mirrorSeq", strconv.FormatInt(s.Seq, 10)))
	})
}

// numberAbove gives up a report that the main panel did not count because its
// number is below the last one. Its traffic is still noted here and goes into
// the next.
func numberAbove(last int64) error {
	return writeTx(func(tx *gorm.DB) error {
		return errors.Join(saveSettingTx(tx, "mirrorSent", ""), saveSettingTx(tx, "mirrorSeq", strconv.FormatInt(last, 10)))
	})
}

// applyTotals takes the main panel's counts over: those are what quotas mean.
// What was used here since the report comes on top.
func applyTotals(seq int64, totals map[string]mirrorCount) error {
	return writeTx(func(tx *gorm.DB) error {
		var sent sentUsage
		v := model.Setting{}
		if tx.Where("key = ?", "mirrorSent").First(&v).Error == nil && v.Value != "" {
			_ = json.Unmarshal([]byte(v.Value), &sent)
		}
		if seq > 0 && sent.Seq == seq {
			for k, u := range sent.Usage {
				if err := tx.Model(&model.MirrorUsage{}).Where("key = ?", usageKey(k, u.Id, u.Term)).
					Updates(map[string]any{"up": gorm.Expr("up - ?", u.Up), "down": gorm.Expr("down - ?", u.Down)}).Error; err != nil {
					return err
				}
			}
			if err := errors.Join(tx.Where("up <= 0 AND down <= 0").Delete(&model.MirrorUsage{}).Error,
				tx.Model(&v).Update("value", "").Error); err != nil {
				return err
			}
		}
		var rows []model.MirrorUsage
		if err := tx.Find(&rows).Error; err != nil {
			return err
		}
		extra := map[string]model.MirrorUsage{}
		for _, r := range rows {
			extra[r.Key] = r
		}
		var ts []xray.ClientTraffic
		var ins []model.Inbound
		if err := errors.Join(tx.Find(&ts).Error, tx.Select("id", "tag", "up", "down", "enable").Find(&ins).Error); err != nil {
			return err
		}
		for _, t := range ts {
			c, ok := totals["c:"+t.Email]
			e, ok2 := extra[usageKey("c:", t.Id, t.Term)]
			if !ok2 {
				e = extra["c:"+t.Email] // noted before the update
			}
			if up, down := c.Up+e.Up, c.Down+e.Down; ok && (up != t.Up || down != t.Down || c.Off == t.Enable) {
				if err := tx.Model(&xray.ClientTraffic{}).Where("id = ?", t.Id).Updates(map[string]any{"up": up, "down": down, "enable": !c.Off}).Error; err != nil {
					return err
				}
			}
		}
		for _, t := range ins {
			c, ok := totals["i:"+t.Tag]
			e, ok2 := extra[usageKey("i:", t.Id, 0)]
			if !ok2 {
				e = extra["i:"+t.Tag]
			}
			if up, down := c.Up+e.Up, c.Down+e.Down; ok && (up != t.Up || down != t.Down) {
				if err := tx.Model(&model.Inbound{}).Where("id = ?", t.Id).Updates(map[string]any{"up": up, "down": down}).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// ---------- the copy ----------

func mirrorFiles() string { return filepath.Join(config.GetDBFolderPath(), "backup-files") }

// beginMirror sets this server's own configs aside and notes the new state.
func beginMirror(mode string) error {
	set := &SettingService{}
	if (&ClusterService{}).HasNodes() {
		return errors.New("hasNodes") // it leads a network of its own
	}
	if MirrorMode() == "" {
		path := filepath.Join(nodeDir(), ownCopy)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			tmp := path + ".tmp"
			_ = os.Remove(tmp)
			if err := database.GetDB().Exec("VACUUM INTO ?", tmp).Error; err != nil {
				return fmt.Errorf("cannot set the own configs aside: %w", err)
			}
			_ = os.Chmod(tmp, 0o600)
			if err := os.Rename(tmp, path); err != nil {
				return err
			}
		}
		if err := errors.Join(set.setString("mirrorHash", ""), set.setString("mirrorSent", ""), database.GetDB().Exec("DELETE FROM mirror_usages").Error, database.GetDB().Exec("DELETE FROM mirror_notes").Error); err != nil {
			return err
		}
		// configs made here since the core started are not in what the core was
		// started with; it begins anew instead of being changed step by step
		_ = (&XrayService{}).StopXray()
		logger.Info("backup: this server is the main server's backup from now on; its own configs are set aside")
	}
	if err := set.setString("nodeMirror", mode); err != nil {
		return err
	}
	mirrorAgent.rest()
	slimChanged()
	return nil
}

// endMirror brings back what was here before, or with restore false keeps the
// copy as this server's own.
func endMirror(restore bool) error {
	if MirrorMode() == "" {
		return nil
	}
	path := filepath.Join(nodeDir(), ownCopy)
	set := &SettingService{}
	if restore {
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("the configs that were set aside are gone: %w", err)
		}
		if err := bringBack(path); err != nil {
			return err
		}
		_ = os.RemoveAll(mirrorFiles())
	}
	for _, k := range []string{"nodeMirror", "mirrorHash", "mirrorSent", "mirrorHosts", "mirrorGrants"} {
		if err := set.setString(k, ""); err != nil {
			return err
		}
	}
	_ = database.GetDB().Exec("DELETE FROM mirror_usages").Error
	_ = database.GetDB().Exec("DELETE FROM mirror_notes").Error
	_ = os.Remove(path)
	mirrorAgent.reset()
	logger.Info("backup: this server is no backup any more")
	(&XrayService{}).SetToNeedRestart()
	(&FirewallService{}).SyncAsync()
	slimChanged()
	return nil
}

// rest forgets why this server was awake when it is told to work another way;
// whoever still needs it says so again within seconds.
func (m *mirrorNodeState) rest() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.awake, m.why, m.asked = false, "", time.Time{}
}

func (m *mirrorNodeState) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.awake, m.why, m.order, m.left, m.problem = false, "", false, nil, ""
	m.asked, m.lastOK, m.backAt, m.atHash = time.Time{}, time.Time{}, time.Time{}, time.Time{}
}

// slimChanged lets the subscription server and the pages follow at once.
func slimChanged() {
	if f := onSlim.Load(); f != nil {
		go (*f)()
	}
}

func columnsOf(tx *gorm.DB, schema, table string) ([]string, error) {
	var out []string
	err := tx.Raw("SELECT name FROM pragma_table_info(?, ?)", table, schema).Scan(&out).Error
	return out, err
}

func bringBack(path string) error {
	db := database.GetDB()
	return db.Connection(func(tx *gorm.DB) error {
		if err := tx.Exec("ATTACH DATABASE ? AS was", path).Error; err != nil {
			return err
		}
		defer tx.Exec("DETACH DATABASE was")
		return tx.Transaction(func(tx *gorm.DB) error {
			for _, t := range mirrorTables {
				now, err1 := columnsOf(tx, "main", t.Name)
				old, err2 := columnsOf(tx, "was", t.Name)
				if err := errors.Join(err1, err2); err != nil {
					return err
				}
				cols := []string{}
				for _, c := range now {
					if slices.Contains(old, c) {
						cols = append(cols, `"`+c+`"`)
					}
				}
				list := strings.Join(cols, ",")
				if err := tx.Exec("DELETE FROM main." + t.Name).Error; err != nil {
					return err
				}
				if len(cols) == 0 {
					continue
				}
				if err := tx.Exec("INSERT INTO main." + t.Name + " (" + list + ") SELECT " + list + " FROM was." + t.Name).Error; err != nil {
					return err
				}
			}
			if err := tx.Exec("DELETE FROM main.settings WHERE key IN ?", mirrorSettings).Error; err != nil {
				return err
			}
			return tx.Exec("INSERT INTO main.settings (key, value) SELECT key, value FROM was.settings WHERE key IN ?", mirrorSettings).Error
		})
	})
}

// applyCopy puts the main server's data in place of the present one,
// and lets with write more in the same transaction.
func applyCopy(c *mirrorCopy, hash string, with ...func(tx *gorm.DB) error) error {
	if len(c.Tables) != len(mirrorTables) {
		return errors.New("the copy is not complete")
	}
	files := map[string]string{}
	if err := os.MkdirAll(mirrorFiles(), 0o700); err != nil {
		return err
	}
	for path, text := range c.Files {
		sum := sha256.Sum256([]byte(text))
		to := filepath.Join(mirrorFiles(), hex.EncodeToString(sum[:10])+".pem")
		if err := os.WriteFile(to, []byte(text), 0o600); err != nil {
			return err
		}
		files[path] = to
	}
	here := func(p string) string {
		if q := files[strings.TrimSpace(p)]; q != "" {
			return q
		}
		return p
	}
	for _, in := range c.Tables["inbounds"] {
		if s, ok := in["stream_settings"].(string); ok {
			in["stream_settings"] = eachFile(s, here)
		}
	}
	for _, o := range c.Tables["outbounds"] {
		// an address of the main server cannot be sent from here
		if ip, _ := o["send_through"].(string); net.ParseIP(ip) != nil && !net.ParseIP(ip).IsUnspecified() && !hasLocalIPv4(ip) {
			o["send_through"] = ""
		}
	}
	c.Settings["subCertFile"], c.Settings["subKeyFile"] = here(c.Settings["subCertFile"]), here(c.Settings["subKeyFile"])
	hosts, _ := json.Marshal(c.Hosts)
	set := &SettingService{}
	sub := set.SubFingerprint()
	err := database.GetDB().Transaction(func(tx *gorm.DB) error {
		var extra []model.MirrorUsage
		if err := tx.Find(&extra).Error; err != nil {
			return err
		}
		notes, err := notesForMain(tx, -1)
		if err != nil {
			return err
		}
		for _, t := range mirrorTables {
			cols, err := columnsOf(tx, "main", t.Name)
			if err != nil {
				return err
			}
			if err := tx.Exec("DELETE FROM " + t.Name).Error; err != nil {
				return err
			}
			rows := []map[string]any{}
			for _, r := range c.Tables[t.Name] {
				row := map[string]any{}
				for k, v := range r {
					if f, ok := v.(float64); ok && f == float64(int64(f)) {
						v = int64(f)
					}
					if slices.Contains(cols, k) {
						row[k] = v
					}
				}
				rows = append(rows, row)
			}
			for part := range slices.Chunk(rows, 40) { // SQLite allows so many values at once
				if err := tx.Table(t.Name).Create(part).Error; err != nil {
					return fmt.Errorf("%s: %w", t.Name, err)
				}
			}
		}
		if err := keepNotes(tx, notes); err != nil {
			return err
		}
		for _, u := range extra { // used here, not yet in the numbers that came
			var err error
			add := map[string]any{"up": gorm.Expr("up + ?", u.Up), "down": gorm.Expr("down + ?", u.Down)}
			if u.RowId > 0 && u.Key[0] == 'c' {
				err = tx.Table("client_traffics").Where("id = ? AND COALESCE(term, 0) = ?", u.RowId, u.Term).Updates(add).Error
			} else if u.RowId > 0 {
				err = tx.Table("inbounds").Where("id = ?", u.RowId).Updates(add).Error
			} else if email, ok := strings.CutPrefix(u.Key, "c:"); ok {
				err = tx.Table("client_traffics").Where("email = ?", email).Updates(add).Error
			} else {
				err = tx.Table("inbounds").Where("tag = ?", u.Key[2:]).Updates(add).Error
			}
			if err != nil {
				return err
			}
		}
		if err := tx.Model(&model.PersonIP{}).Where("blocked = ?", true).Update("blocked", false).Error; err != nil {
			return err
		}
		for _, x := range c.Blocked {
			row := model.PersonIP{PersonId: x.PersonId, IP: x.IP, Blocked: true, FirstSeen: time.Now().Unix(), LastSeen: time.Now().Unix()}
			if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "person_id"}, {Name: "ip"}},
				DoUpdates: clause.Assignments(map[string]any{"blocked": true})}).Create(&row).Error; err != nil {
				return err
			}
		}
		values := maps.Clone(c.Settings)
		for k := range values {
			if !slices.Contains(mirrorSettings, k) {
				delete(values, k) // a newer main panel; this one does not know it
			}
		}
		values["mirrorHosts"], values["mirrorHash"] = string(hosts), hash
		for k, v := range values {
			res := tx.Model(&model.Setting{}).Where("key = ?", k).Update("value", v)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				if err := tx.Create(&model.Setting{Key: k, Value: v}).Error; err != nil {
					return err
				}
			}
		}
		for _, f := range with {
			if err := f(tx); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if set.SubFingerprint() != sub {
		slimChanged()
	}
	(&FirewallService{}).SyncAsync()
	return nil
}

// ---------- the core of a backup ----------

// followMirror brings the running core in line with the copy without
// interrupting anybody, where that is possible.
func (s *XrayService) followMirror(now bool) {
	if !MirrorOn() {
		return
	}
	if MirrorAsleep() || !s.IsXrayRunning() {
		if now || s.IsXrayRunning() || !MirrorAsleep() {
			if err := s.RestartXray(false); err != nil {
				logger.Warning("backup: ", err)
			}
		}
		return
	}
	lock.Lock()
	next, err := s.GetXrayConfig()
	if err != nil {
		lock.Unlock()
		logger.Warning("backup: ", err)
		return
	}
	done := p.GetConfig().Equals(next) || s.applyLive(p.GetConfig(), next)
	lock.Unlock()
	if !done {
		if err := s.RestartXray(false); err != nil {
			logger.Warning("backup: ", err)
		}
	}
}

// applyLive changes the running core from one config to the next and reports
// whether that was possible. Clients come and go one by one; an inbound that
// is different otherwise is closed and opened again; the rest of them never
// notice. Called with the lock held.
func (s *XrayService) applyLive(old, next *xray.Config) bool {
	a, b := *old, *next
	a.InboundConfigs, b.InboundConfigs, a.RouterConfig, b.RouterConfig = nil, nil, nil, nil
	if !a.Equals(&b) {
		return false
	}
	var routing struct {
		Script string `json:"script"`
	}
	_ = json.Unmarshal(next.RouterConfig, &routing)
	if err := s.xrayAPI.Init(p.GetAPIAddr()); err != nil {
		return false
	}
	defer s.xrayAPI.Close()
	have := map[string]*xray.InboundConfig{}
	for i := range old.InboundConfigs {
		have[old.InboundConfigs[i].Tag] = &old.InboundConfigs[i]
	}
	want := map[string]bool{}
	for i := range next.InboundConfigs {
		want[next.InboundConfigs[i].Tag] = true
	}
	for tag := range have {
		if !want[tag] {
			if err := s.xrayAPI.DelInbound(tag); err != nil && !strings.Contains(err.Error(), "not") {
				return false
			}
		}
	}
	for i := range next.InboundConfigs {
		in := &next.InboundConfigs[i]
		was := have[in.Tag]
		if was != nil && was.Equals(in) {
			continue
		}
		if was != nil {
			if ok, err := s.applyClients(was, in); err != nil {
				return false
			} else if ok {
				continue
			}
			if err := s.xrayAPI.DelInbound(in.Tag); err != nil {
				return false
			}
		}
		j, err := json.Marshal(in)
		if err != nil || s.xrayAPI.AddInbound(j) != nil {
			return false
		}
	}
	if !bytes.Equal(old.RouterConfig, next.RouterConfig) {
		if routing.Script != "" || s.xrayAPI.ReplaceRules(next.RouterConfig) != nil {
			return false
		}
	}
	p.SetConfig(next)
	return true
}

// applyClients handles two versions of an inbound that differ in clients only.
func (s *XrayService) applyClients(was, in *xray.InboundConfig) (bool, error) {
	var a, b map[string]any
	if json.Unmarshal(was.Settings, &a) != nil || json.Unmarshal(in.Settings, &b) != nil {
		return false, nil
	}
	ca, ok1 := a["clients"].([]any)
	cb, ok2 := b["clients"].([]any)
	delete(a, "clients")
	delete(b, "clients")
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	w := *was
	w.Settings = in.Settings
	if !ok1 || !ok2 || !bytes.Equal(x, y) || !w.Equals(in) {
		return false, nil
	}
	if len(cb) == 0 && model.Protocol(in.Protocol) == model.Shadowsocks {
		return false, nil
	}
	index := func(l []any) map[string]string {
		out := map[string]string{}
		for _, c := range l {
			m, _ := c.(map[string]any)
			j, _ := json.Marshal(m)
			out[str(m, "email")] = string(j)
		}
		return out
	}
	ia, ib := index(ca), index(cb)
	if len(ia) != len(ca) || len(ib) != len(cb) {
		return false, nil // clients without a name
	}
	for email, j := range ia {
		if ib[email] != j {
			if err := s.xrayAPI.RemoveUser(in.Tag, email); err != nil && !strings.Contains(err.Error(), "not found") {
				return false, err
			}
		}
	}
	for _, c := range cb {
		m, _ := c.(map[string]any)
		email := str(m, "email")
		if ia[email] == ib[email] {
			continue
		}
		raw, _ := json.Marshal(m)
		var client model.Client
		if json.Unmarshal(raw, &client) != nil {
			return false, errors.New("unreadable client")
		}
		if err := s.xrayAPI.AddUser(in.Protocol, in.Tag, xrayUserPayload(b, &client)); err != nil {
			return false, err
		}
	}
	return true, nil
}

// leaveOut drops inbounds a backup cannot run: their address is not on this
// server, or something else has their port. One of them would keep the core
// from starting at all.
func (s *XrayService) leaveOut(cfg *xray.Config) {
	if !MirrorOn() {
		return
	}
	held := map[string]bool{}
	if p != nil && p.IsRunning() {
		for _, in := range p.GetConfig().InboundConfigs {
			held[string(in.Listen)+" "+string(in.Port)] = true
		}
	}
	left, busy := []string{}, map[string]string{}
	cfg.InboundConfigs = slices.DeleteFunc(cfg.InboundConfigs, func(in xray.InboundConfig) bool {
		if in.Tag == "api" || held[string(in.Listen)+" "+string(in.Port)] {
			return false
		}
		listen := strings.Trim(string(in.Listen), `" `)
		port, _, _ := strings.Cut(strings.Trim(string(in.Port), `" `), ",")
		why := ""
		if ip := net.ParseIP(listen); listen != "" && ip == nil {
			return false // a socket file
		} else if ip != nil && !ip.IsUnspecified() && !isLocalIP(ip) {
			why = "address"
		} else if n, err := strconv.Atoi(port); err == nil {
			if why = portTaken(listen, n); why != "" {
				if who := portHolder(n); who != "" {
					busy[port] = who
				}
			}
		}
		if why != "" {
			left = append(left, port+" "+why)
		}
		return why != ""
	})
	slices.Sort(left)
	mirrorAgent.mu.Lock()
	defer mirrorAgent.mu.Unlock()
	mirrorAgent.busy = busy
	if !slices.Equal(mirrorAgent.left, left) {
		mirrorAgent.left = left
		if len(left) > 0 {
			logger.Warning("backup: these inbounds cannot run here: ", strings.Join(left, ", "))
		}
	}
}

func isLocalIP(ip net.IP) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return true
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && (n.IP.Equal(ip) || n.IP.IsLoopback() && ip.IsLoopback()) {
			return true
		}
	}
	return false
}

func portTaken(listen string, port int) string {
	addr := net.JoinHostPort(listen, strconv.Itoa(port))
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return "busy"
	}
	l.Close()
	u, err := net.ListenPacket("udp", addr)
	if err != nil {
		return "busy"
	}
	u.Close()
	return ""
}

// KeepMirror makes the copy this server's own and takes it out of the network:
// for when the main server is gone for good.
func KeepMirror() error {
	if !MirrorOn() {
		return errors.New("this server is no backup")
	}
	StopNodeAgent()
	mirrorAgent.stop()
	if err := endMirror(false); err != nil {
		StartNodeAgent()
		return err
	}
	if _, err := LeaveCluster(2*time.Second, 20*time.Second); err != nil {
		return err
	}
	// the tunnels are gone, and with them the addresses some inbounds listened
	// on; one such inbound would keep the core from starting
	var ins []model.Inbound
	if err := database.GetDB().Select("id", "listen").Find(&ins).Error; err != nil {
		return err
	}
	for _, in := range ins {
		if ip := net.ParseIP(strings.TrimSpace(in.Listen)); ip != nil && !ip.IsUnspecified() && !isLocalIP(ip) {
			if err := database.GetDB().Model(&model.Inbound{}).Where("id = ?", in.Id).Update("listen", "").Error; err != nil {
				return err
			}
		}
	}
	(&XrayService{}).SetToNeedRestart()
	(&FirewallService{}).SyncAsync()
	return nil
}
