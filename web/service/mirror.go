package service

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/xray"

	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// The backup: one server of the network that holds what this one holds. Same
// clients, same keys, same rules, same subscription links; only the address
// differs. It keeps a copy of its own, so it needs nobody when this server is
// lost. What people use there is counted here as well, so a quota is one quota
// wherever it is used.
//
// This file is the main panel's side; mirror_node.go is the backup's.
// ---------------------------------------------------------------------------

const (
	mirrorLive  = "live"
	mirrorSleep = "sleep"
)

var (
	ErrMirrorRole = errors.New("an entry server cannot be a backup; choose a server abroad")
	ErrMirrorOne  = errors.New("there is a backup already; switch it off first")
	ErrMirrorOld  = errors.New("update Shabah on that server first")
)

// mirrorTables are copied as they are, without the columns that change by
// themselves all the time.
var mirrorTables = []struct {
	Name  string
	Moves []string // left out of the comparison
}{
	{"inbounds", []string{"up", "down"}},
	{"client_traffics", []string{"up", "down"}},
	{"outbounds", []string{"up", "down"}},
	{"routing_rules", nil},
	{"people", []string{"last_online", "backup_at", "entry_at"}},
	{"person_devices", []string{"last_seen", "last_ip", "fetches"}},
}

// mirrorSettings are what makes the backup behave the same. Everything about
// the panel itself, its login, port and bot, stays its own.
var mirrorSettings = []string{
	"xrayTemplateConfig", "remarkModel", "timeLocation", "outboundTestUrl", "warp", "ipBlockAfterRemove",
	"subEnable", "subPort", "subPath", "subDomain", "subCertFile", "subKeyFile", "subUpdates", "subEncrypt", "subShowInfo", "subURI",
	"subJsonPath", "subJsonURI", "subJsonMux", "subJsonRules", "subPage", "subTitle", "subSupport", "subAnnounce",
	"adBlock", "adBlockAll", "adultBlock", "adultBlockAll", "listLinks",
}

// MirrorHosts are the addresses the two servers have in links.
type MirrorHosts struct {
	Main       string `json:"main"`
	Backup     string `json:"backup"`
	BackupName string `json:"backupName"`
	Moved      bool   `json:"moved,omitempty"`  // direct links lead to the backup
	Hidden     bool   `json:"hidden,omitempty"` // its address was given up: no links for it
	Name       string `json:"name,omitempty"`   // of the subscription, which moves by itself
}

// mirrorCopy is everything the backup needs.
type mirrorCopy struct {
	Tables   map[string][]map[string]any `json:"tables"`
	Settings map[string]string           `json:"settings"`
	Files    map[string]string           `json:"files"` // certificates, by the path they have here
	Blocked  []blockedIP                 `json:"blocked"`
	Hosts    MirrorHosts                 `json:"hosts"`
}

type blockedIP struct {
	PersonId int    `json:"p"`
	IP       string `json:"ip" gorm:"column:ip"`
}

type mirrorCount struct {
	Up   int64 `json:"u,omitempty"`
	Down int64 `json:"d,omitempty"`
	Off  bool  `json:"o,omitempty"` // switched off: quota or date
	// whose it is and since when; a backup before 1.27 sends the name alone
	Id    int   `json:"i,omitempty"`
	Term  int64 `json:"t,omitempty"`
	Since int64 `json:"s,omitempty"` // ms, the backup's clock
}

type mirrorRequest struct {
	Hash   string                 `json:"hash"`
	Seq    int64                  `json:"seq,omitempty"`
	Usage  map[string]mirrorCount `json:"usage,omitempty"`
	Online []string               `json:"online,omitempty"`
	Notes  []mirrorNote           `json:"notes,omitempty"`
	Report *MirrorReport          `json:"report,omitempty"`
	Now    int64                  `json:"now,omitempty"` // ms, its clock
	IPs    map[string][]string    `json:"ips,omitempty"` // addresses that count for a limit there
}

type mirrorResponse struct {
	Mode   string                 `json:"mode"`
	Wake   bool                   `json:"wake,omitempty"`
	Seq    int64                  `json:"seq,omitempty"`  // counted
	Last   int64                  `json:"last,omitempty"` // not counted: reports have to be numbered above this
	Hash   string                 `json:"hash"`
	Copy   *mirrorCopy            `json:"copy,omitempty"`
	Totals map[string]mirrorCount `json:"totals"`
	Notes  []int                  `json:"notes,omitempty"` // taken
	Check  *mirrorCheck           `json:"check,omitempty"`
	Grants map[int][]uint32       `json:"grants,omitempty"` // the routes that lead to the backup, by tunnel
	IPs    map[string][]string    `json:"ips,omitempty"`    // the same here
	Hand   *handOrder             `json:"hand,omitempty"`   // it is to become the main server
}

// mirrorNode is the backup, or nil.
func mirrorNode() *model.Node {
	var ns []model.Node
	if database.GetDB().Where("mirror <> '' AND status = ?", "active").Order("id").Limit(1).Find(&ns).Error != nil || len(ns) == 0 {
		return nil
	}
	return &ns[0]
}

func mirrorID() int {
	if n := mirrorNode(); n != nil {
		return n.Id
	}
	return 0
}

// SetMirror makes a server the backup, changes how it works, or ends it ("").
func (s *ClusterService) SetMirror(id int, mode string) error {
	if mode != "" && mode != mirrorLive && mode != mirrorSleep {
		return errors.New("unknown backup mode")
	}
	db := database.GetDB()
	var n model.Node
	if err := db.Where("id = ? AND status = ?", id, "active").First(&n).Error; err != nil {
		return ErrNodeUnknown
	}
	if mode != "" {
		if n.Role == "entry" {
			return ErrMirrorRole
		}
		if m := mirrorNode(); m != nil && m.Id != id {
			return ErrMirrorOne
		}
		var info struct {
			Mirror *MirrorReport `json:"mirror"`
		}
		_ = json.Unmarshal([]byte(n.Info), &info)
		if info.Mirror == nil {
			return ErrMirrorOld
		}
	}
	if mode == "" && n.Mirror != "" {
		stopMirrorSetup()
	}
	if err := db.Model(&n).Updates(map[string]any{"mirror": mode, "mirror_wake": false}).Error; err != nil {
		return err
	}
	ensureMirrorPairs()
	_ = (&TunnelService{}).Prune()
	go (&RelayService{}).ApplySelf()
	return nil
}

// WakeMirror switches a sleeping backup on by hand, or lets it sleep again.
// From then on that is what counts, also for a setup that is under way.
func (s *ClusterService) WakeMirror(id int, on bool) error {
	if err := (&SettingService{}).setString("mirrorSetupWoke", ""); err != nil {
		return err
	}
	return s.wakeMirror(id, on)
}

func (s *ClusterService) wakeMirror(id int, on bool) error {
	return database.GetDB().Model(&model.Node{}).Where("id = ? AND mirror = ?", id, mirrorSleep).Update("mirror_wake", on).Error
}

// ensureMirrorPairs reserves a tunnel to the backup for every entry that has
// one to this server.
func ensureMirrorPairs() {
	m := mirrorNode()
	if m == nil {
		return
	}
	var entries []int
	if database.GetDB().Model(&model.Relay{}).Where("exit_node = 0 AND mode <> 'direct' AND entry_node <> ?", m.Id).Distinct().Pluck("entry_node", &entries).Error != nil {
		return
	}
	for _, e := range entries {
		if _, err := (&TunnelService{}).EnsurePair(e, m.Id); err != nil {
			logger.Warning("backup: no tunnel for it: ", err)
		}
	}
}

// withBackup adds the backup to a route that leads to this server.
func withBackup(sp RelaySpec, r model.Relay, m *model.Node) RelaySpec {
	if m == nil || r.ExitNode != 0 || r.TargetHost != "" || r.EntryNode == m.Id {
		return sp
	}
	port := strconv.Itoa(r.TargetPort)
	end := RelayEnd{}
	if r.Mode == "direct" {
		if host := nodeEndpoint(m); host != "" {
			end.Target = net.JoinHostPort(host, port)
		}
	} else {
		var p model.TunnelPair
		if database.GetDB().Where("entry_node = ? AND exit_node = ?", r.EntryNode, m.Id).First(&p).Error != nil {
			return sp
		}
		ea, xa, err := pairAddrs(p.Net)
		if err != nil {
			return sp
		}
		end = RelayEnd{Target: net.JoinHostPort(xa, port), Pair: p.Id, Local: ea, Device: "shb" + strconv.Itoa(p.Id)}
	}
	if end.Target != "" {
		sp.Backup, sp.Spread = end, m.Mirror == mirrorLive
	}
	return sp
}

// ---------- the copy ----------

// makeCopy collects what the backup gets.
func makeCopy(m *model.Node) (*mirrorCopy, string, error) {
	c := &mirrorCopy{Tables: map[string][]map[string]any{}, Settings: map[string]string{}, Files: map[string]string{}, Blocked: []blockedIP{}}
	db := database.GetDB()
	err := db.Transaction(func(tx *gorm.DB) error {
		for _, t := range mirrorTables {
			rows := []map[string]any{}
			if err := tx.Table(t.Name).Order("id").Find(&rows).Error; err != nil {
				return err
			}
			c.Tables[t.Name] = rows
		}
		return tx.Model(&model.PersonIP{}).Where("blocked = ?", true).Order("person_id, ip").Select("person_id", "ip").Scan(&c.Blocked).Error
	})
	if err != nil {
		return nil, "", err
	}
	set := &SettingService{}
	for _, k := range mirrorSettings {
		v, err := set.getString(k)
		if err != nil {
			return nil, "", err
		}
		c.Settings[k] = v
	}
	file := func(path string) {
		if path = strings.TrimSpace(path); path != "" && c.Files[path] == "" {
			if b, err := os.ReadFile(path); err == nil && len(b) < 1<<20 {
				c.Files[path] = string(b)
			}
		}
	}
	file(c.Settings["subCertFile"])
	file(c.Settings["subKeyFile"])
	// what listens on a tunnel's end here listens on the end of its twin there
	twin := map[string]string{}
	var pairs []model.TunnelPair
	if err := db.Where("exit_node IN ?", []int{0, m.Id}).Find(&pairs).Error; err != nil {
		return nil, "", err
	}
	for _, a := range pairs {
		for _, b := range pairs {
			if a.ExitNode == 0 && b.ExitNode == m.Id && a.EntryNode == b.EntryNode {
				_, x, _ := pairAddrs(a.Net)
				_, y, _ := pairAddrs(b.Net)
				twin[x] = y
			}
		}
	}
	self, _ := (&TunnelService{}).endpointOf(0)
	for _, in := range c.Tables["inbounds"] {
		listen, _ := in["listen"].(string)
		listen = strings.TrimSpace(listen)
		switch {
		case twin[listen] != "":
			in["listen"] = twin[listen]
		case listen != "" && listen == self:
			in["listen"] = ""
		}
		stream, _ := in["stream_settings"].(string)
		eachFile(stream, func(p string) string { file(p); return p })
	}
	c.Hosts = hostsOf(m)
	hash, err := copyHash(c)
	return c, hash, err
}

// copyHash changes when something that matters does, not with every byte used.
func copyHash(c *mirrorCopy) (string, error) {
	h := sha256.New()
	e := json.NewEncoder(h)
	for _, t := range mirrorTables {
		for _, row := range c.Tables[t.Name] {
			still := map[string]any{}
			for k, v := range row {
				if !slices.Contains(t.Moves, k) {
					still[k] = v
				}
			}
			if err := e.Encode(still); err != nil {
				return "", err
			}
		}
		_ = e.Encode(t.Name)
	}
	if err := errors.Join(e.Encode(c.Settings), e.Encode(c.Files), e.Encode(c.Blocked), e.Encode(c.Hosts)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)[:12]), nil
}

// eachFile calls f for every certificate path of an inbound's transport and
// returns the settings with what f made of them.
func eachFile(stream string, f func(string) string) string {
	if !strings.Contains(stream, "File") {
		return stream
	}
	var v any
	if json.Unmarshal([]byte(stream), &v) != nil {
		return stream
	}
	changed := false
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case map[string]any:
			for k, y := range t {
				if p, ok := y.(string); ok && (k == "certificateFile" || k == "keyFile") && p != "" {
					if q := f(p); q != p {
						t[k], changed = q, true
					}
					continue
				}
				walk(y)
			}
		case []any:
			for _, y := range t {
				walk(y)
			}
		}
	}
	walk(v)
	if !changed {
		return stream
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return stream
	}
	return string(b)
}

// ---------- answering the backup ----------

func (h *clusterHandler) mirror(w http.ResponseWriter, r *http.Request) {
	ref := h.verifiedNode(w, r)
	if ref == nil {
		return
	}
	var req mirrorRequest
	body := http.MaxBytesReader(w, r.Body, 4<<20)
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if h.handGave(w, ref, &req) {
		return
	}
	// what was used there counts even if it is no backup any more
	out := mirrorResponse{Mode: ref.Mirror, Seq: req.Seq}
	if req.Seq > 0 && len(req.Usage) > 0 {
		var old errOldReport
		late := int64(0)
		if req.Now > 0 { // the two clocks may differ
			late = time.Now().UnixMilli() - req.Now
		}
		if err := countMirrorAt(ref.Id, req.Seq, req.Usage, late); errors.As(err, &old) {
			out.Seq, out.Last = 0, int64(old)
		} else if err != nil {
			unavailable(w, err)
			return
		}
		seenByUse(req.Usage)
	}
	if len(req.Notes) > 0 {
		var err error
		if req.Now > 0 { // the two clocks may differ
			for i := range req.Notes {
				req.Notes[i].At += time.Now().UnixMilli() - req.Now
			}
		}
		if out.Notes, err = takeNotes(req.Notes); err != nil {
			unavailable(w, err)
			return
		}
	}
	if ref.Mirror == "" {
		mirrorOnline.set(nil)
		writeJSON(w, http.StatusOK, out)
		return
	}
	mirrorOnline.set(req.Online)
	setAllowedThere(req.IPs)
	out.IPs = allowedHere()
	if len(req.Online) > 0 {
		database.GetDB().Exec("UPDATE people SET last_online = ? WHERE id IN (SELECT person_id FROM client_traffics WHERE email IN ?)", time.Now().Unix(), req.Online)
		seenOn("backup_at", "email IN ?", req.Online)
	}
	copy, hash, err := makeCopy(ref.Node)
	if err != nil {
		unavailable(w, err)
		return
	}
	if out.Grants, err = grantsFor(ref.Node); err != nil {
		unavailable(w, err)
		return
	}
	out.Hash = hash
	setupRun.heardOf(ref.Id, hash == req.Hash, req.Report)
	out.Check = setupRun.checkOf(ref.Id)
	out.Wake = ref.MirrorWake || iranSilent(time.Now())
	if hash != req.Hash {
		out.Copy = copy
	}
	if out.Totals, err = mirrorTotals(database.GetDB()); err != nil {
		unavailable(w, err)
		return
	}
	if h.handStep(w, ref, &req, &out, hash == req.Hash) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		_ = json.NewEncoder(z).Encode(out)
		_ = z.Close()
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}

// errOldReport is a report numbered below the last one that was counted, which
// is the number it holds: the backup's clock went back.
type errOldReport int64

func (e errOldReport) Error() string { return "the report is numbered below the last one" }

// countMirror adds what people used on the backup, each report once.
func countMirror(node int, seq int64, usage map[string]mirrorCount) error {
	return countMirrorAt(node, seq, usage, 0)
}

// countMirrorAt also knows how far the backup's clock is behind, in ms.
func countMirrorAt(node int, seq int64, usage map[string]mirrorCount, late int64) error {
	s := &InboundService{}
	renewed := false
	err := writeTx(func(tx *gorm.DB) error {
		var before model.Node
		if err := tx.Select("mirror_seq").Where("id = ?", node).Limit(1).Find(&before).Error; err != nil {
			return err
		}
		res := tx.Model(&model.Node{}).Where("id = ? AND mirror_seq < ?", node, seq).Update("mirror_seq", seq)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			var n model.Node
			if err := tx.Select("mirror_seq").First(&n, node).Error; err != nil {
				return err
			}
			if n.MirrorSeq > seq {
				return errOldReport(n.MirrorSeq)
			}
			return nil // counted before, the answer got lost
		}
		// a term that ended meanwhile ends first: what came after belongs to the next
		var err error
		if renewed, _, err = s.autoRenewClients(tx); err != nil {
			return err
		}
		ins, cl, err := ownersOf(tx, before.MirrorSeq+late, usage, late)
		if err != nil {
			return err
		}
		if err := s.addInboundTraffic(tx, ins); err != nil {
			return err
		}
		return s.addClientTraffic(tx, cl)
	})
	if err != nil {
		return err
	}
	// quotas and dates are looked at as after every report of the own core
	if err, restart := s.AddTraffic(nil, nil); err != nil {
		logger.Warning("backup: ", err)
	} else if restart || renewed {
		(&XrayService{}).SetToNeedRestart()
	}
	return nil
}

// ownersOf finds whom a report is about. A name is no proof: it may have gone to
// somebody else since. What belongs to a term that is over counts for that
// person's days, not for the term that runs now. last is when the report before
// this one was made: all of this was used after it.
func ownersOf(tx *gorm.DB, last int64, usage map[string]mirrorCount, late int64) (ins []*xray.Traffic, cl []*xray.ClientTraffic, err error) {
	for k, u := range usage {
		if u.Up < 0 || u.Down < 0 || u.Up+u.Down == 0 {
			continue
		}
		if tag, ok := strings.CutPrefix(k, "i:"); ok {
			if u.Id > 0 {
				var in model.Inbound
				if err := tx.Select("id", "tag").Where("id = ?", u.Id).Limit(1).Find(&in).Error; err != nil {
					return nil, nil, err
				}
				if in.Id == 0 {
					continue
				}
				tag = in.Tag
			}
			ins = append(ins, &xray.Traffic{IsInbound: true, Tag: tag, Up: u.Up, Down: u.Down})
			continue
		}
		email, ok := strings.CutPrefix(k, "c:")
		if !ok {
			continue
		}
		var was model.FormerName
		q := tx.Where("traffic_id = ?", u.Id)
		if u.Id == 0 {
			q = tx.Where("email = ?", email)
		}
		if err := q.Order("at DESC").Limit(1).Find(&was).Error; err != nil {
			return nil, nil, err
		}
		if u.Id == 0 && was.TrafficId > 0 && last < (was.At+1)*1000 {
			var now xray.ClientTraffic
			if err := tx.Select("id").Where("email = ?", email).Limit(1).Find(&now).Error; err != nil {
				return nil, nil, err
			}
			if now.Id != 0 && now.Id != was.TrafficId {
				// used before or after the name changed hands: nobody can tell, so
				// nobody pays. The next report is clear again.
				logger.Warningf("backup: %d bytes under the name %q are nobody's: the backup has an older version and the name went to somebody else", u.Up+u.Down, email)
				continue
			}
			u.Id = was.TrafficId
		}
		t := &xray.ClientTraffic{Email: email, Up: u.Up, Down: u.Down}
		if u.Since > 0 {
			t.Since = u.Since + late
		}
		if u.Id == 0 {
			cl = append(cl, t)
			continue
		}
		var row xray.ClientTraffic
		if err := tx.Where("id = ?", u.Id).Limit(1).Find(&row).Error; err != nil {
			return nil, nil, err
		}
		switch {
		case row.Id > 0 && (u.Term == row.Term || u.Since == 0):
			t.Email = row.Email
			cl = append(cl, t)
		case row.Id > 0:
			t.Email, t.PersonId = row.Email, row.PersonId
			err = addPersonDays(tx, []*xray.ClientTraffic{t}, []*xray.ClientTraffic{t})
		case was.PersonId > 0:
			err = keepForPerson(tx, was.PersonId, t)
		}
		if err != nil {
			return nil, nil, err
		}
	}
	return ins, cl, nil
}

// iranSilent: every server in Iran stopped reporting although this one is
// fine, so nobody there reaches this address any more.
func iranSilent(now time.Time) bool {
	var ns []model.Node
	if database.GetDB().Where("status = ? AND role = ?", "active", "entry").Find(&ns).Error != nil || len(ns) == 0 {
		return false
	}
	silent := 0
	for i := range ns {
		quiet := now.Sub(time.Unix(ns[i].LastSeen, 0))
		if ns[i].LastSeen == 0 || quiet > 7*24*time.Hour || !reach.insideOf(&ns[i]) {
			continue // long gone, or not there
		}
		if quiet < 3*time.Minute {
			return false
		}
		silent++
	}
	return silent > 0 && now.Sub(panelStarted) > 5*time.Minute
}

var panelStarted = time.Now()

// onlineThere are the people using the backup, for the pages of this panel.
type onlineThere struct {
	mu   sync.Mutex
	list []string
	at   time.Time
}

var mirrorOnline = &onlineThere{}

func (o *onlineThere) set(l []string) {
	o.mu.Lock()
	changed := !slices.Equal(o.list, l)
	o.list, o.at = l, time.Now()
	o.mu.Unlock()
	if changed {
		live.announce()
	}
}

func (o *onlineThere) get() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if time.Since(o.at) > time.Minute {
		return nil
	}
	return o.list
}

// ShareHosts tells which addresses links get: the main server's, as far as it
// differs from the one asked, and the backup's. ok is false without a backup.
func ShareHosts() (h MirrorHosts, mainLost, ok bool) {
	if MirrorOn() {
		v, _ := (&SettingService{}).getString("mirrorHosts")
		if json.Unmarshal([]byte(v), &h) != nil || h.Backup == "" || h.Main == "" {
			return h, false, false
		}
		return h, mirrorAgent.lost(), true
	}
	if database.GetDB() == nil {
		return h, false, false
	}
	m := mirrorNode()
	if m == nil || nodeEndpoint(m) == "" {
		return h, false, false
	}
	return hostsOf(m), false, true
}

func hostsOf(m *model.Node) MirrorHosts {
	st := loadServe()
	h := MirrorHosts{Main: mainAddress(), Backup: nodeEndpoint(m), BackupName: m.Name, Moved: st.moved()}
	if h.Moved {
		h.Name = st.Name
	}
	gone, _ := (&SettingService{}).getString("goneAddress")
	h.Hidden = gone != "" && gone == h.Backup
	return h
}
