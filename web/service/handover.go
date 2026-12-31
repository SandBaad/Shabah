package service

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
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
)

// ---------------------------------------------------------------------------
// The main server and its backup change places. The main server is well, only
// its address is of no use any more, so it hands everything over itself and
// becomes the backup of the new one. It can be done again with the next.
//
//	ask    the backup opens the port of the server network, the main panel
//	       looks whether it can be reached there
//	given  the backup has everything; the main panel only serves and counts
//	       now, and tells the other servers where to go
//	flip   the other one answers as the main panel: this one is its backup
//	former the same, and servers that were away are still shown the way
//
// Both keep their cores, tunnels and people the whole time. The number 0 means
// "this server" in every table, so the two change numbers on the way over.
// ---------------------------------------------------------------------------

const (
	handKey    = "handover"
	handFile   = "handover.json"
	handAsk    = "ask"
	handGiven  = "given"
	handFlip   = "flip"
	handFormer = "former"
	handTook   = "took"

	handWait   = 2 * time.Minute     // for an answer of the backup
	handSettle = 100 * time.Second   // for the other servers to change over
	handShow   = 90 * 24 * time.Hour // the way to the new main panel is shown so long
	handDrain  = 10 * time.Minute    // those who are still connected here get so long
)

// handState is what a server that hands over, or did, keeps about it.
type handState struct {
	Step  string       `json:"step"`
	Since int64        `json:"since"`
	To    int          `json:"to,omitempty"` // the backup's number
	Name  string       `json:"name,omitempty"`
	Nonce string       `json:"nonce,omitempty"`
	Port  int          `json:"port,omitempty"`
	Err   string       `json:"err,omitempty"` // why the last try ended
	Addr  string       `json:"addr,omitempty"`
	Pairs map[int]int  `json:"pairs,omitempty"` // tunnel of each server to the new main one
	Me    NodeIdentity `json:"me,omitzero"`     // who this server is from then on
	Key   string       `json:"key,omitempty"`
	Cert  string       `json:"cert,omitempty"`
	CA    string       `json:"ca,omitempty"`
	TLS   [2]string    `json:"tls,omitzero"` // to be known by servers that come late
}

var (
	ErrHandStep  = errors.New("handStep")
	ErrHandLink  = errors.New("handLink")
	ErrHandOlder = errors.New("handOlder")

	handMu sync.Mutex
	// restartPanel starts the panel anew without touching the core
	restartPanel = func() { _ = (&PanelService{}).RestartPanel(500 * time.Millisecond) }
)

func loadHand(tx *gorm.DB) (h handState) {
	var st model.Setting
	if tx != nil && tx.Where("key = ?", handKey).Limit(1).Find(&st).Error == nil && st.Value != "" {
		_ = json.Unmarshal([]byte(st.Value), &h)
	}
	return h
}

func (h handState) save(tx *gorm.DB) error {
	b, _ := json.Marshal(h)
	return saveSettingTx(tx, handKey, string(b))
}

// HandingOver reports whether nothing may be changed here right now.
func HandingOver() bool {
	s := loadHand(database.GetDB()).Step
	return s == handGiven || s == handFlip || s == handTook
}

// HandReads are the requests that change nothing and go on meanwhile.
func HandReads(path string) bool {
	return slices.Contains([]string{"nodes/list", "nodes/serve", "nodes/links", "nodes/handover/cancel", "server/status"}, path)
}

// notesUse reports whether what is used here has to be told to a main panel.
func notesUse(tx *gorm.DB) bool { return MirrorOn() || loadHand(tx).Step == handGiven }

// ---------- what goes along ----------

// crown is everything that makes a server the main one.
type crown struct {
	Cluster string                      `json:"cluster"`
	You     int                         `json:"you"` // the number you had, which the other one has now
	Tables  map[string][]map[string]any `json:"tables"`
	Set     map[string]string           `json:"set"`
	From    []string                    `json:"from"` // addresses that direct links had
	Moved   *MirrorHosts                `json:"moved,omitempty"`
	Port    int                         `json:"port"`
}

type handOrder struct {
	Nonce string `json:"nonce"`
	Port  int    `json:"port"` // the one it had, if it is free there
	Crown *crown `json:"crown,omitempty"`
}

type handReport struct {
	Nonce string `json:"nonce"`
	Port  int    `json:"port,omitempty"`
	Err   string `json:"err,omitempty"`
}

// movedTo shows a server of the network the way to its new main panel.
type movedTo struct {
	Addr string `json:"addr"`
	Port int    `json:"port"`
	Pair int    `json:"pair,omitempty"` // the tunnel that leads there
}

// handTables go along besides what a backup has anyway. In each, these columns
// hold numbers of servers.
var handTables = []struct {
	Name  string
	Nodes []string
}{
	{"nodes", nil},
	{"relays", nil},
	{"tunnel_pairs", []string{"entry_node", "exit_node"}},
	{"entry_meters", []string{"node_id"}},
	{"entry_traffics", []string{"node_id"}},
	{"former_names", nil},
	{"person_days", nil},
	{"person_ips", nil},
	{"mirror_receipts", nil},
	{"reach_minutes", []string{"node"}},
	{"reach_nets", nil},
	{"reach_visits", nil},
	{"reach_events", nil},
}

// handSettings are about the network and the owner, not about one server. The
// panel's own address and login stay each server's own.
var handSettings = []string{
	keyClusterID, keyClusterCAKey, keyClusterCACert, keyClusterTLSKey, keyClusterTLSCrt, "tunnelPool", "smartTunnel", "subViaRelay",
	"tgBotEnable", "tgBotToken", "tgBotChatId", "tgBotProxy", "tgBotNotifyOnly", "tgRunTime", "tgBotBackup", "tgBotLoginNotify", "tgCpu", "tgLang", "tgEvents",
	"smtpEnable", "smtpHost", "smtpPort", "smtpUser", "smtpPass", "smtpFrom", "smtpName", "smtpTo", "smtpSecurity", "smtpEvents",
	"notifyCpu", "notifyMemory", "expireDiff", "trafficDiff", "globalReset", "globalResetLast", "listsAuto", "reachEnable", "reachLearn", "updateChannel",
}

func asNum(v any) int {
	switch n := v.(type) {
	case int64:
		return int(n)
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

// makeCrown writes down the network the way the new main server sees it.
func (s *ClusterService) makeCrown(tx *gorm.DB, m *model.Node, self map[string]any, port int) (*crown, error) {
	c := &crown{You: m.Id, Port: port, Tables: map[string][]map[string]any{}, Set: map[string]string{}}
	c.Cluster, _ = s.settingService.getString(keyClusterID)
	swap := func(id int) int {
		switch id {
		case 0:
			return m.Id
		case m.Id:
			return 0
		}
		return id
	}
	for _, t := range handTables {
		rows, out := []map[string]any{}, []map[string]any{}
		if err := tx.Table(t.Name).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			for _, k := range t.Nodes {
				r[k] = swap(asNum(r[k]))
			}
			switch t.Name {
			case "nodes":
				if asNum(r["id"]) == m.Id {
					continue // it is the main server now
				}
			case "relays":
				// what led to either of the two leads to the main server
				in := swap(asNum(r["entry_node"]))
				to := asNum(r["exit_node"])
				if r["entry_node"] = in; to == 0 || to == m.Id {
					if to = 0; in == 0 {
						to = m.Id
					}
				}
				if r["exit_node"] = to; in == to {
					continue
				}
			}
			out = append(out, r)
		}
		if t.Name == "nodes" {
			out = append(out, self)
		}
		c.Tables[t.Name] = out
	}
	for _, k := range handSettings {
		v, err := s.settingService.getString(k)
		if err != nil {
			return nil, err
		}
		c.Set[k] = v
	}
	c.Set[keySelfName] = m.Name
	if m.Endpoint != "" {
		c.Set["tunnelEndpoint"] = m.Endpoint
	}
	own, _ := (&TunnelService{}).endpointOf(0)
	c.From = []string{mainAddress(), own}
	if st := loadServe(); st.moved() {
		h := hostsOf(m)
		c.Moved = &h
	}
	return c, nil
}

// ---------- on the main server ----------

// StartHandover begins to make the backup the main server.
func (s *ClusterService) StartHandover() error {
	serveMu.Lock()
	defer serveMu.Unlock()
	handMu.Lock()
	defer handMu.Unlock()
	db := database.GetDB()
	h := loadHand(db)
	if s := h.view(); s != nil && s.Err == "" {
		return nil // asked twice
	}
	m, err := backupReady()
	if err != nil {
		return err
	}
	// with a name, people are led there first; without one this is all there is
	if st := loadServe(); st.Step != serveOn && !(st.Step == "" && ServeName() == "") {
		return ErrHandStep
	}
	if rep, _ := setupRun.reportOf(m); rep == nil || !rep.Hands {
		return fmt.Errorf("%w %s", ErrHandOlder, m.Name)
	}
	var links int64
	if err := db.Model(&model.CtlLink{}).Where("node_id = ?", m.Id).Count(&links).Error; err != nil {
		return err
	}
	if links > 0 {
		return ErrHandLink
	}
	var ns []model.Node
	if err := db.Where("status = ? AND id <> ? AND last_seen > ?", "active", m.Id, time.Now().Unix()-90).Order("id").Find(&ns).Error; err != nil {
		return err
	}
	for _, n := range ns {
		var info struct {
			Moves bool `json:"moves"`
		}
		if _ = json.Unmarshal([]byte(n.Info), &info); !info.Moves {
			return fmt.Errorf("%w %s", ErrHandOlder, n.Name)
		}
	}
	stopMirrorSetup()
	logger.Warningf("handover: %q is to become the main server", m.Name)
	return writeTx(handState{Step: handAsk, Since: time.Now().Unix(), To: m.Id, Name: m.Name, Nonce: hex.EncodeToString(randomBytes(16)), Port: s.Port()}.save)
}

// CancelHandover ends one that got stuck: the backup has everything and does
// not answer any more.
func (s *ClusterService) CancelHandover() error {
	handMu.Lock()
	defer handMu.Unlock()
	h := loadHand(database.GetDB())
	if h.Step != handAsk && !(h.Step == handGiven && h.stuck()) {
		return ErrHandStep
	}
	return s.keepCrown("")
}

func (h handState) stuck() bool {
	return h.Step == handGiven && time.Since(time.Unix(h.Since, 0)) > handWait && handRun.confirmed().IsZero()
}

// keepCrown ends a handover that did not happen. What was used here meanwhile
// is in this server's own counts already.
func (s *ClusterService) keepCrown(why string) error {
	handRun.stop()
	_ = os.Remove(filepath.Join(nodeDir(), handFile))
	logger.Warning("handover: this server stays the main one: ", why)
	return writeTx(func(tx *gorm.DB) error {
		return errors.Join(tx.Exec("DELETE FROM mirror_usages").Error, handState{Err: why, Since: time.Now().Unix()}.save(tx))
	})
}

// HandView is what the page shows of it.
type HandView struct {
	Step  string `json:"step"`
	Err   string `json:"err,omitempty"`
	Stuck bool   `json:"stuck,omitempty"`
}

func (h handState) view() *HandView {
	switch {
	case h.Step == handAsk && time.Since(time.Unix(h.Since, 0)) > handWait:
		return &HandView{Err: "silent"}
	case h.Step == handAsk || h.Step == handGiven || h.Step == handFlip:
		return &HandView{Step: h.Step, Stuck: h.stuck()}
	case h.Err != "" && time.Since(time.Unix(h.Since, 0)) < time.Hour:
		return &HandView{Err: h.Err}
	}
	return nil
}

// handGave answers a backup that has everything already but did not hear it,
// or could not take it. It is the same answer: nothing is counted twice.
func (h *clusterHandler) handGave(w http.ResponseWriter, ref *nodeRef, req *mirrorRequest) bool {
	handMu.Lock()
	defer handMu.Unlock()
	st := loadHand(database.GetDB())
	if st.Step != handGiven && st.Step != handFlip || st.To != ref.Id {
		return false
	}
	if r := req.Report; st.Step == handGiven && r != nil && r.Hand != nil && r.Hand.Nonce == st.Nonce && r.Hand.Err != "" {
		if err := h.cs.keepCrown(r.Hand.Err); err != nil {
			unavailable(w, err)
			return true
		}
		return false
	}
	b, err := os.ReadFile(filepath.Join(nodeDir(), handFile))
	if err != nil {
		unavailable(w, err)
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
	return true
}

// handStep goes on with a handover, with the backup on the line. same says that
// its copy is this server's data. It reports whether it has answered itself.
func (h *clusterHandler) handStep(w http.ResponseWriter, ref *nodeRef, req *mirrorRequest, out *mirrorResponse, same bool) bool {
	handMu.Lock()
	defer handMu.Unlock()
	st := loadHand(database.GetDB())
	if st.Step != handAsk || st.To != ref.Id || st.view().Err != "" {
		return false
	}
	out.Hand = &handOrder{Nonce: st.Nonce, Port: st.Port}
	if req.Report == nil || req.Report.Hand == nil || req.Report.Hand.Nonce != st.Nonce {
		return false
	}
	fail := func(why string) bool {
		out.Hand = nil
		if err := h.cs.keepCrown(why); err != nil {
			logger.Warning("handover: ", err)
		}
		return false
	}
	r := req.Report.Hand
	if r.Err != "" {
		return fail(r.Err)
	}
	host := nodeEndpoint(ref.Node)
	addr := net.JoinHostPort(host, strconv.Itoa(r.Port))
	if !doorOpen(addr, st.Nonce) {
		if time.Since(time.Unix(st.Since, 0)) > 45*time.Second {
			return fail("handClosed " + strconv.Itoa(r.Port))
		}
		return false
	}
	if !same {
		return false // with the next word it has the latest
	}
	if err := h.cs.give(ref.Node, &st, addr, r.Port, out); errors.Is(err, errHandAgain) {
		out.Hand = &handOrder{Nonce: st.Nonce, Port: st.Port}
		return false
	} else if err != nil {
		return fail(err.Error())
	}
	b, err := os.ReadFile(filepath.Join(nodeDir(), handFile))
	if err != nil {
		unavailable(w, err)
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
	return true
}

// doorOpen reports whether the backup itself answers there.
func doorOpen(addr, nonce string) bool {
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	b := make([]byte, len(nonce))
	_, err = io.ReadFull(c, b)
	return err == nil && string(b) == nonce
}

// give hands everything over in one piece: the counts that go along and the
// moment from which what is used here is told to the new main server are one.
func (s *ClusterService) give(m *model.Node, st *handState, addr string, port int, out *mirrorResponse) error {
	ca, caKey, err := s.caPair()
	if err != nil {
		return err
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	own, _ := (&TunnelService{}).endpointOf(0)
	fixed := "" // only if its owner had to say it: with a new address it is the new one
	if own != localPublicIPv4() {
		fixed = own
	}
	me := model.Node{Id: m.Id, Name: s.SelfName(), Role: "backup"}
	serial, cert, err := s.nodeCert(&me, pub, ca, caKey)
	if err != nil {
		return err
	}
	_, pin, err := s.ControllerTLS()
	if err != nil {
		return err
	}
	self := map[string]any{"id": m.Id, "name": me.Name, "role": me.Role, "status": "active", "public_key": base64.StdEncoding.EncodeToString(pub), "fingerprint": Fingerprint(pub),
		"challenge": "", "serial": serial, "cert_pem": cert, "address": own, "public_ip": localPublicIPv4(), "endpoint": fixed, "version": config.GetVersion(), "info": "{}",
		"last_seen": time.Now().Unix(), "created_at": time.Now().Unix(), "own": false, "mirror": mirrorSleep, "mirror_wake": false, "mirror_seq": 0}
	next := *st
	next.Step, next.Since, next.Addr, next.Port = handGiven, time.Now().Unix(), addr, port
	next.Key = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	next.Cert = cert
	next.CA, _ = s.settingService.getString(keyClusterCACert)
	next.TLS[0], _ = s.settingService.getString(keyClusterTLSCrt)
	next.TLS[1], _ = s.settingService.getString(keyClusterTLSKey)
	next.Me = NodeIdentity{Name: me.Name, Role: me.Role, Addr: addr, Pin: pin, NodeID: m.Id}
	next.Me.Cluster, _ = s.settingService.getString(keyClusterID)
	next.Pairs = map[int]int{}
	var pairs []model.TunnelPair
	if err := database.GetDB().Where("exit_node = ?", m.Id).Find(&pairs).Error; err != nil {
		return err
	}
	for _, p := range pairs {
		next.Pairs[p.EntryNode] = p.Id
	}
	err = writeTx(func(tx *gorm.DB) error {
		if _, now, err := makeCopy(m); err != nil || now != out.Hash { // changed this very moment
			return errors.Join(err, errHandAgain)
		}
		c, err := s.makeCrown(tx, m, self, port)
		if err != nil {
			return err
		}
		if out.Totals, err = mirrorTotals(tx); err != nil {
			return err
		}
		out.Hand = &handOrder{Nonce: st.Nonce, Port: port, Crown: c}
		b, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if err := writeSecret(handFile, b); err != nil {
			return err
		}
		return errors.Join(tx.Exec("DELETE FROM mirror_usages").Error, tx.Exec("DELETE FROM mirror_notes").Error, next.save(tx))
	})
	if err != nil {
		return err
	}
	logger.Warningf("handover: %q has everything now", m.Name)
	handRun.start()
	return nil
}

// mirrorTotals are the counts of everybody and every inbound.
func mirrorTotals(tx *gorm.DB) (map[string]mirrorCount, error) {
	out := map[string]mirrorCount{}
	var ts []xray.ClientTraffic
	var ins []model.Inbound
	if err := errors.Join(tx.Find(&ts).Error, tx.Select("tag", "up", "down", "enable").Find(&ins).Error); err != nil {
		return nil, err
	}
	for _, t := range ts {
		out["c:"+t.Email] = mirrorCount{Up: t.Up, Down: t.Down, Off: !t.Enable}
	}
	for _, i := range ins {
		out["i:"+i.Tag] = mirrorCount{Up: i.Up, Down: i.Down, Off: !i.Enable}
	}
	return out, nil
}

// ---------- waiting for the new main server ----------

type handWatch struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	ok     time.Time         // the new one answered as the main panel
	told   map[int]time.Time // servers that were shown the way, and when last
}

var handRun handWatch

func (w *handWatch) confirmed() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ok
}

func (w *handWatch) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cancel != nil {
		w.cancel()
	}
	w.cancel, w.ok, w.told = nil, time.Time{}, nil
}

func (w *handWatch) start() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel, w.told = cancel, map[int]time.Time{}
	go w.run(ctx)
}

// way is what a server of the network is told by a main panel that has handed over.
func (w *handWatch) way(node int) *movedTo {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ok.IsZero() {
		return nil
	}
	h := loadHand(database.GetDB())
	if h.Step != handGiven || node == h.To {
		return nil
	}
	w.told[node] = time.Now()
	return &movedTo{Addr: h.Addr, Port: h.Port, Pair: h.Pairs[node]}
}

func (w *handWatch) run(ctx context.Context) {
	h := loadHand(database.GetDB())
	client, err := h.client()
	if err != nil {
		logger.Warning("handover: ", err)
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		if w.confirmed().IsZero() {
			rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			var resp heartbeatResponse
			st, err := postJSON(rctx, client, "https://"+h.Addr+"/v1/heartbeat", heartbeatRequest{Version: config.GetVersion(), Info: json.RawMessage(`{"moves":true}`)}, &resp)
			cancel()
			if err != nil || st != http.StatusOK || resp.Status != "ok" {
				logger.Debug("handover: not yet: ", st, " ", err)
				continue
			}
			logger.Warningf("handover: %q answers as the main server", h.Name)
			w.mu.Lock()
			w.ok = time.Now()
			w.mu.Unlock()
		}
		if !w.settled() {
			continue
		}
		if ctx.Err() == nil {
			if err := (&ClusterService{}).becomeBackup(); err != nil {
				logger.Error("handover: cannot become the backup, next try soon: ", err)
				continue
			}
		}
		return
	}
}

// settled reports whether every server that is there has gone over.
func (w *handWatch) settled() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if time.Since(w.ok) > handSettle {
		return true
	}
	h := loadHand(database.GetDB())
	var ns []model.Node
	if database.GetDB().Select("id", "last_seen").Where("status = ? AND id <> ? AND last_seen > ?", "active", h.To, h.Since-90).Find(&ns).Error != nil {
		return false
	}
	return !slices.ContainsFunc(ns, func(n model.Node) bool {
		at, told := w.told[n.Id]
		return !told || time.Since(at) < 30*time.Second
	})
}

func (h handState) client() (*http.Client, error) {
	pair, err := tls.X509KeyPair([]byte(h.Cert), []byte(h.Key))
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(h.CA))
	return clusterClient(pinnedTLS(h.Me.Pin, pool, &pair)), nil
}

// becomeBackup makes the former main server the backup of the new one. Its
// tunnels go on: they are in the plan it starts with.
func (s *ClusterService) becomeBackup() error {
	handMu.Lock()
	defer handMu.Unlock()
	db := database.GetDB()
	h := loadHand(db)
	if h.Step != handGiven {
		return nil
	}
	plan := &nodePlan{}
	rs, err1 := (&RelayService{}).SpecsFor(0)
	ts, err2 := (&TunnelService{}).SpecsFor(0)
	cs, err3 := (&TunnelService{}).CarriesFor(0)
	if err := errors.Join(err1, err2, err3); err != nil {
		return err
	}
	plan.set(rs, ts, cs, time.Now())
	if err := errors.Join(plan.save(&h.Me), writeSecret("key.pem", []byte(h.Key)), writeSecret("cert.pem", []byte(h.Cert)), writeSecret("ca.pem", []byte(h.CA))); err != nil {
		return err
	}
	// when it is no backup any more it is an empty server, not a second one with
	// the same people
	path := filepath.Join(nodeDir(), ownCopy)
	_ = os.Remove(path)
	if err := db.Exec("VACUUM INTO ?", path).Error; err != nil {
		return err
	}
	_ = os.Chmod(path, 0o600)
	err := db.Connection(func(tx *gorm.DB) error {
		if err := tx.Exec("ATTACH DATABASE ? AS was", path).Error; err != nil {
			return err
		}
		defer tx.Exec("DETACH DATABASE was")
		if err := tx.Exec("PRAGMA was.secure_delete = ON").Error; err != nil {
			return err
		}
		for _, t := range mirrorTables {
			if err := tx.Exec("DELETE FROM was." + t.Name).Error; err != nil {
				return err
			}
		}
		// nor may the keys of the network lie around in it
		return tx.Exec("DELETE FROM was.settings WHERE key NOT IN ?", mirrorSettings).Error
	})
	if err != nil {
		return err
	}
	h.Step, h.Since = handFlip, time.Now().Unix()
	err = writeTx(func(tx *gorm.DB) error {
		for _, t := range []string{"nodes", "node_invites", "relays", "tunnel_pairs", "ctl_links", "entry_meters", "entry_traffics"} {
			if err := tx.Exec("DELETE FROM " + t).Error; err != nil {
				return err
			}
		}
		for k, v := range map[string]string{keyClusterEnable: "false", keyClusterID: "", keyClusterCAKey: "", keyClusterCACert: "", keyClusterTLSKey: "", keyClusterTLSCrt: "",
			"tgBotEnable": "false", "smtpEnable": "false", "globalReset": "", "mainAddress": "", "nodeMirror": mirrorSleep, "mirrorHash": "", "mirrorSent": "", "mirrorHosts": "", "mirrorGrants": ""} {
			if err := saveSettingTx(tx, k, v); err != nil {
				return err
			}
		}
		return errors.Join(Serve{}.save(tx), h.save(tx))
	})
	if err != nil {
		return err
	}
	logger.Warningf("handover: %q is the main server now, this one is its backup", h.Name)
	if err := FinishHandover(); err != nil {
		return err
	}
	restartPanel()
	return nil
}

// FinishHandover does what is left after the database has changed over. It runs
// again at every start, in case the last one was cut off.
func FinishHandover() error {
	db := database.GetDB()
	switch h := loadHand(db); h.Step {
	case handGiven:
		handRun.start()
	case handFlip:
		b, _ := json.MarshalIndent(h.Me, "", "  ")
		if err := writeSecret("identity.json", b); err != nil {
			return err
		}
		_ = os.Remove(filepath.Join(nodeDir(), handFile))
		h.Step, h.Key, h.Cert = handFormer, "", ""
		if err := writeTx(h.save); err != nil {
			return err
		}
		if err := db.Exec("VACUUM").Error; err != nil { // the network's key is not to be found in what was deleted
			logger.Debug("handover: ", err)
		}
	case handTook:
		for _, f := range []string{"identity.json", "cert.pem", "ca.pem", "key.pem", "relays.json", ownCopy} {
			if err := os.Remove(filepath.Join(nodeDir(), f)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return writeTx(handState{}.save)
	}
	return nil
}

// drains reports since when this server has been a former main one that still
// has its people.
func handDrains() time.Time {
	h := loadHand(database.GetDB())
	if at := time.Unix(h.Since, 0); h.Step == handFormer && time.Since(at) < handDrain {
		return at
	}
	return time.Time{}
}

// ---------- on the backup that becomes the main server ----------

var errHandAgain = errors.New("once more")

var errTook = errors.New("this server is the main one now")

type handDoor struct {
	mu    sync.Mutex
	ln    net.Listener
	say   *handReport
	times int
}

var ownDoor handDoor

func (d *handDoor) report() *handReport {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.say
}

// doorPort is open while the main panel tries it.
func (d *handDoor) port() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ln == nil || d.say == nil {
		return 0
	}
	return d.say.Port
}

func (d *handDoor) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ln != nil {
		d.ln.Close()
	}
	d.ln = nil
}

func (d *handDoor) open(o *handOrder) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.say != nil && d.say.Nonce == o.Nonce && (d.ln != nil || d.say.Err != "") {
		return
	}
	if d.ln != nil {
		d.ln.Close()
	}
	d.say = &handReport{Nonce: o.Nonce}
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(o.Port))
	if err != nil {
		ln, err = net.Listen("tcp", ":0")
	}
	if err != nil {
		d.say.Err = err.Error()
		return
	}
	d.ln, d.say.Port = ln, ln.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.SetDeadline(time.Now().Add(5 * time.Second))
			_, _ = io.WriteString(c, o.Nonce)
			c.Close()
		}
	}()
	time.AfterFunc(handWait+time.Minute, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.ln == ln {
			ln.Close()
			d.ln = nil
		}
	})
	(&FirewallService{}).SyncAsync()
}

// obey does what the main panel asks of its backup in a handover.
func (d *handDoor) obey(o *handOrder) error {
	if o == nil {
		d.close()
		return nil
	}
	if o.Crown == nil {
		d.open(o)
		return nil
	}
	err := takeCrown(o.Crown)
	d.close()
	if err != nil {
		logger.Error("handover: cannot take over: ", err)
		d.mu.Lock()
		d.say = &handReport{Nonce: o.Nonce, Err: truncateRunes(err.Error(), 200)}
		d.mu.Unlock()
		return err
	}
	return errTook
}

// MovedForGood gives an inbound's rows the addresses they are shown with while
// the backup serves. The subscription server puts it in.
var MovedForGood func(in *model.Inbound, h MirrorHosts)

// takeCrown makes this backup the main server. Either all of it happens or
// nothing.
func takeCrown(c *crown) error {
	id := LoadNodeIdentity()
	if id == nil || !MirrorOn() || id.NodeID != c.You || id.Cluster != c.Cluster {
		return errors.New("this is not for this server")
	}
	have, err := os.ReadFile(filepath.Join(nodeDir(), "ca.pem"))
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(have)) != strings.TrimSpace(c.Set[keyClusterCACert]) {
		return errors.New("another network")
	}
	if _, err := parseEd25519Key(c.Set[keyClusterCAKey]); err != nil {
		return err
	}
	if _, err := tls.X509KeyPair([]byte(c.Set[keyClusterTLSCrt]), []byte(c.Set[keyClusterTLSKey])); err != nil {
		return err
	}
	for _, t := range handTables {
		if c.Tables[t.Name] == nil {
			return errors.New("not complete: " + t.Name)
		}
	}
	to := localPublicIPv4()
	if e := c.Set["tunnelEndpoint"]; e != "" {
		to = e
	} else if c.Moved != nil {
		to = c.Moved.Backup
	}
	err = writeTx(func(tx *gorm.DB) error {
		for _, t := range []string{"node_invites", "ctl_links"} {
			if err := tx.Exec("DELETE FROM " + t).Error; err != nil {
				return err
			}
		}
		for _, t := range handTables {
			if err := fillTable(tx, t.Name, c.Tables[t.Name]); err != nil {
				return err
			}
		}
		// what was used here since the last report is in the counts already, but
		// not in the days
		var left []model.MirrorUsage
		if err := tx.Where("key LIKE 'c%' AND row_id > 0").Find(&left).Error; err != nil {
			return err
		}
		for _, u := range left {
			var row xray.ClientTraffic
			if err := tx.Where("id = ?", u.RowId).Limit(1).Find(&row).Error; err != nil {
				return err
			}
			if t := (&xray.ClientTraffic{Email: row.Email, PersonId: row.PersonId, Up: u.Up, Down: u.Down}); row.Id > 0 {
				if err := addPersonDays(tx, []*xray.ClientTraffic{t}, []*xray.ClientTraffic{t}); err != nil {
					return err
				}
			}
		}
		if err := errors.Join(tx.Exec("DELETE FROM mirror_usages").Error, tx.Exec("DELETE FROM mirror_notes").Error); err != nil {
			return err
		}
		var ins []model.Inbound
		if err := tx.Find(&ins).Error; err != nil {
			return err
		}
		for _, in := range ins {
			was := in.StreamSettings
			if c.Moved != nil && MovedForGood != nil {
				MovedForGood(&in, *c.Moved)
			}
			for _, from := range c.From {
				if text, ok := readdress(in.StreamSettings, from, to); ok {
					in.StreamSettings = text
				}
			}
			if in.StreamSettings != was {
				if err := tx.Model(&model.Inbound{}).Where("id = ?", in.Id).Update("stream_settings", in.StreamSettings).Error; err != nil {
					return err
				}
			}
		}
		set := map[string]string{keyClusterEnable: "true", keyClusterPort: strconv.Itoa(c.Port), keyClusterHost: "", "clusterListen": "", keySelfRole: "exit", "tunnelEndpoint": "", "mainAddress": "", "goneAddress": "", serveKey: "",
			"nodeMirror": "", "mirrorHash": "", "mirrorSent": "", "mirrorHosts": "", "mirrorGrants": "", "nodeOwn": ""}
		if c.Moved != nil { // the reason for all this
			set["goneAddress"] = c.Moved.Main
		}
		for k, v := range c.Set {
			if slices.Contains(handSettings, k) || k == keySelfName || k == "tunnelEndpoint" {
				set[k] = v
			}
		}
		for k, v := range set {
			if err := saveSettingTx(tx, k, v); err != nil {
				return err
			}
		}
		return handState{Step: handTook, Since: time.Now().Unix()}.save(tx)
	})
	if err != nil {
		return err
	}
	logger.Warning("handover: this server is the main one now")
	return nil
}

func fillTable(tx *gorm.DB, name string, rows []map[string]any) error {
	cols, err := columnsOf(tx, "main", name)
	if err != nil {
		return err
	}
	if err := tx.Exec("DELETE FROM " + name).Error; err != nil {
		return err
	}
	clean := []map[string]any{}
	for _, r := range rows {
		row := map[string]any{}
		for k, v := range r {
			if f, ok := v.(float64); ok && f == float64(int64(f)) {
				v = int64(f)
			}
			if slices.Contains(cols, k) {
				row[k] = v
			}
		}
		clean = append(clean, row)
	}
	for part := range slices.Chunk(clean, 40) { // SQLite allows so many values at once
		if err := tx.Table(name).Create(part).Error; err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

// ---------- the other servers ----------

// followMove goes to the new main panel if it is there and is the right one:
// the same key, the same network. Until then everything stays as it is.
func followMove(ctx context.Context, id *NodeIdentity, to *movedTo, plan *nodePlan, cfg *tls.Config) bool {
	if to == nil || to.Addr == "" || to.Addr == id.Addr {
		return false
	}
	try := func(dial func(context.Context, string, string) (net.Conn, error)) bool {
		c := clusterClient(cfg)
		defer c.CloseIdleConnections()
		if dial != nil {
			c.Transport.(*http.Transport).DialContext = dial
		}
		rctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		var resp heartbeatResponse
		st, err := postJSON(rctx, c, "https://"+to.Addr+"/v1/heartbeat", heartbeatRequest{Version: config.GetVersion(), Info: json.RawMessage(`{"moves":true}`)}, &resp)
		return err == nil && st == http.StatusOK && resp.Status == "ok"
	}
	there := try(nil)
	if !there && to.Pair > 0 {
		there = try(func(ctx context.Context, _, _ string) (net.Conn, error) {
			return carries.dialExit(ctx, to.Pair, to.Port)
		})
	}
	if !there {
		logger.Warning("server network: the main panel moved, but the new one does not answer yet: ", to.Addr)
		return false
	}
	// from the next start on, the way through a tunnel is the one to the new one
	for i := range plan.Carries {
		if plan.Carries[i].Main = 0; plan.Carries[i].Pair == to.Pair {
			plan.Carries[i].Main = to.Port
		}
	}
	next := *id
	next.Addr = to.Addr
	b, _ := json.MarshalIndent(next, "", "  ")
	if err := errors.Join(plan.save(id), saveNodeCtl(nil), writeSecret("identity.json", b)); err != nil {
		logger.Warning("server network: ", err)
		return false
	}
	logger.Warningf("server network: the main panel is at %s now", to.Addr)
	return true
}

// movedServer shows servers that were away during a handover the way. It knows
// them by their certificates and tells them nothing else.
func movedServer() (*http.Server, error) {
	h := loadHand(database.GetDB())
	if h.Step != handFormer || time.Since(time.Unix(h.Since, 0)) > handShow {
		return nil, nil
	}
	pair, err := tls.X509KeyPair([]byte(h.TLS[0]), []byte(h.TLS[1]))
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(h.CA))
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			http.Error(w, "client certificate required", http.StatusUnauthorized)
			return
		}
		n := 0
		if u := r.TLS.VerifiedChains[0][0].URIs; len(u) > 0 {
			n, _ = strconv.Atoi(u[0].Path[strings.LastIndex(u[0].Path, "/")+1:])
		}
		writeJSON(w, http.StatusOK, heartbeatResponse{Status: "moved", Moved: &movedTo{Addr: h.Addr, Port: h.Port, Pair: h.Pairs[n]}})
	})
	return &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: time.Minute,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}, ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: pool}}, nil
}

// movedPort is the port it listens on.
func movedPort() int {
	h := loadHand(database.GetDB())
	if h.Step != handFormer || time.Since(time.Unix(h.Since, 0)) > handShow || (&ClusterService{}).Enabled() {
		return 0
	}
	return (&ClusterService{}).Port()
}

// StopHandover pauses the wait while the panel restarts; it goes on afterwards.
func StopHandover() { handRun.stop() }
