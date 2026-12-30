package service

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/xray"

	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// Serving from the backup. The main server is well but its address is blocked:
// every direct link gets the backup's address, and the name of the subscription
// moves to the backup. The main server stays the one that decides, tunnels stay
// as they are, and the way back is the same switch.
// ---------------------------------------------------------------------------

const (
	serveKey  = "serve"
	serveDNS  = "dns"  // links lead to the backup, its name has to
	serveOn   = "on"   // both do
	serveBack = "back" // links lead to the main server again, the name has to
)

// Serve is where the panel stands with it.
type Serve struct {
	Step  string     `json:"step"` // "" while the main server serves
	Since int64      `json:"since,omitempty"`
	Name  string     `json:"name,omitempty"` // of the subscription
	Was   string     `json:"was,omitempty"`  // how the backup worked before
	DNS   *DNSChange `json:"dns,omitempty"`  // made through Cloudflare
}

var (
	ErrServeNoBackup = errors.New("noBackup")
	ErrServeNotReady = errors.New("notReady")
	ErrServeNoName   = errors.New("noName")
	ErrServeRaw      = errors.New("rawName")
	ErrServeOwnName  = errors.New("ownName")
	ErrServeStep     = errors.New("wrongStep")
	ErrServeAddress  = errors.New("badAddress")
)

var serveMu sync.Mutex

func loadServe() (s Serve) {
	v, _ := (&SettingService{}).getString(serveKey)
	_ = json.Unmarshal([]byte(v), &s)
	return s
}

func (s Serve) moved() bool { return s.Step == serveDNS || s.Step == serveOn }

func (s Serve) save(tx *gorm.DB) error {
	v := ""
	if s.Step != "" {
		b, _ := json.Marshal(s)
		v = string(b)
	}
	return saveSettingTx(tx, serveKey, v)
}

// subAddress is where apps fetch their subscription: the address behind a proxy
// if the owner wrote one, else this panel's own.
func subAddress(name string) (*url.URL, error) {
	set := &SettingService{}
	if v, _ := set.GetSubURI(); strings.TrimSpace(v) != "" {
		u, err := url.Parse(strings.TrimSpace(v))
		if err == nil && u.Hostname() != "" && (u.Scheme == "http" || u.Scheme == "https") {
			if !strings.HasSuffix(u.Path, "/") {
				u.Path += "/"
			}
			u.RawQuery, u.Fragment = "", ""
			return u, nil
		}
	}
	port, err := set.GetSubPort()
	if err != nil {
		return nil, err
	}
	path, _ := set.GetSubPath()
	if v, _ := set.GetSubDomain(); v != "" {
		name = v
	}
	u := &url.URL{Scheme: "http", Host: net.JoinHostPort(name, strconv.Itoa(port)), Path: path}
	if v, _ := set.GetSubCertFile(); v != "" {
		u.Scheme = "https"
	}
	return u, nil
}

func isName(h string) bool {
	return net.ParseIP(h) == nil && strings.Contains(h, ".") && !strings.ContainsAny(h, " /:@") && len(h) < 254
}

// ServeName is the name of the subscription as far as the settings tell.
func ServeName() string {
	u, err := subAddress("")
	if err != nil || !isName(u.Hostname()) {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// backupReady says why the backup could not serve everybody right now, or nil.
func backupReady() (*model.Node, error) {
	m := mirrorNode()
	if m == nil || nodeEndpoint(m) == "" {
		return nil, ErrServeNoBackup
	}
	rep, at := setupRun.reportOf(m)
	why := ""
	switch {
	case rep == nil || time.Since(at) > 90*time.Second:
		why = "silent"
	case !rep.Serves:
		why = "older"
	case rep.Problem != "":
		why = rep.Problem
	case rep.At == 0 || time.Since(setupRun.copiedAt(m.Id)) > 90*time.Second:
		why = "stale"
	case len(rep.Left) > 0:
		why = strings.Join(rep.Left, ", ")
	case rep.Awake && rep.Core != nil && !*rep.Core:
		why = "core"
	}
	if why != "" {
		return m, fmt.Errorf("%w %s", ErrServeNotReady, why)
	}
	return m, nil
}

// StartServe sends everybody to the backup. Nothing else changes: not the
// tunnels, not who decides.
func (s *ClusterService) StartServe(name string) error {
	serveMu.Lock()
	defer serveMu.Unlock()
	now := loadServe()
	if now.moved() {
		return nil // asked twice
	}
	m, err := backupReady()
	if err != nil {
		return err
	}
	if own := ServeName(); own != "" {
		name = own
	}
	if name = strings.ToLower(strings.TrimSpace(name)); !isName(name) {
		return ErrServeNoName
	}
	// the settings may name an address that apps use, whatever was typed here
	if u, err := subAddress(name); err != nil || !strings.EqualFold(u.Hostname(), name) {
		return ErrServeRaw
	}
	// what leads to the main server for its tunnels and servers must not move along
	for _, k := range []string{"tunnelEndpoint", keyClusterHost} {
		if v, _ := s.settingService.getString(k); strings.EqualFold(strings.TrimSpace(v), name) {
			return ErrServeOwnName
		}
	}
	next := Serve{Step: serveDNS, Since: time.Now().Unix(), Name: name, Was: m.Mirror}
	if now.Step == serveBack {
		next.Was, next.DNS = now.Was, now.DNS
	}
	if m.Mirror == mirrorSleep {
		if err := s.SetMirror(m.Id, mirrorLive); err != nil {
			return err
		}
	}
	logger.Warningf("serving from the backup %q: links lead there now", m.Name)
	return writeTx(next.save)
}

// ServeBack leads everybody to the main server again. address is its new one,
// if it got one: rows that were written by hand get it too.
func (s *ClusterService) ServeBack(address string) error {
	serveMu.Lock()
	defer serveMu.Unlock()
	now := loadServe()
	if !now.moved() {
		return nil
	}
	now.Step, now.Since = serveBack, time.Now().Unix()
	if address = strings.TrimSpace(address); address == "" {
		return writeTx(now.save)
	}
	if ip := net.ParseIP(address); ip == nil || ip.To4() == nil || ip.IsPrivate() || ip.IsLoopback() || ip.IsUnspecified() {
		return ErrServeAddress
	}
	old := mainAddress()
	return writeTx(func(tx *gorm.DB) error {
		var ins []model.Inbound
		if err := tx.Select("id", "stream_settings").Find(&ins).Error; err != nil {
			return err
		}
		for _, in := range ins {
			if text, ok := readdress(in.StreamSettings, old, address); ok {
				if err := tx.Model(&model.Inbound{}).Where("id = ?", in.Id).Update("stream_settings", text).Error; err != nil {
					return err
				}
			}
		}
		return errors.Join(saveSettingTx(tx, "mainAddress", address), now.save(tx))
	})
}

// mainAddress is this server's address in links. After it got a new one its
// tunnels may well go on over the old.
func mainAddress() string {
	if v, _ := (&SettingService{}).getString("mainAddress"); v != "" {
		return v
	}
	v, _ := (&TunnelService{}).endpointOf(0)
	if v == "" {
		v = (&ClusterService{}).Host()
	}
	return v
}

func readdress(stream, from, to string) (string, bool) {
	var v map[string]any
	if from == "" || from == to || json.Unmarshal([]byte(stream), &v) != nil {
		return "", false
	}
	rows, _ := v["externalProxy"].([]any)
	found := false
	for _, x := range rows {
		if ep, _ := x.(map[string]any); ep["dest"] == from {
			ep["dest"], found = to, true
		}
	}
	b, err := json.MarshalIndent(v, "", "  ")
	return string(b), found && err == nil
}

// ---------- does the name lead there, and does it say the right thing ----------

// PlannedLinks are the links a made-up client gets under a name, from the same
// code that answers apps. The subscription server puts it in.
var PlannedLinks func(host string) []string

const (
	CheckHeader  = "X-Shabah-Check"
	checkSubPath = "shabah-check"
	checkAsk     = "shabah-check-ask\x00"
	checkSays    = "shabah-check-says\x00"
)

type serveAsk struct {
	Nonce string `json:"n"`
	Name  string `json:"h"`
	Key   []byte `json:"k"` // the main panel's
	Sig   []byte `json:"s"`
}

type serveSays struct {
	Nonce string `json:"n"`
	Who   int    `json:"who"`   // 0: the main server
	Links string `json:"links"` // what the made-up client gets, as a hash
	Sig   []byte `json:"s"`
}

func linksHash(links []string) string {
	h := sha256.Sum256([]byte(strings.Join(links, "\n")))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func (a serveSays) text() []byte {
	return fmt.Appendf(nil, "%s%s\x00%d\x00%s", checkSays, a.Nonce, a.Who, a.Links)
}

func (s *ClusterService) newAsk(name string) (header, nonce string, err error) {
	pair, _, err := s.ControllerTLS()
	if err != nil {
		return "", "", err
	}
	key, ok := pair.PrivateKey.(ed25519.PrivateKey)
	if !ok {
		return "", "", errors.New("the key of this panel cannot sign")
	}
	spki, _ := x509.MarshalPKIXPublicKey(key.Public())
	a := serveAsk{Nonce: randomUUID(), Name: name, Key: spki}
	a.Sig = ed25519.Sign(key, []byte(checkAsk+a.Nonce+"\x00"+name))
	b, _ := json.Marshal(a)
	return base64.RawURLEncoding.EncodeToString(b), a.Nonce, nil
}

// AnswerServeCheck is what the subscription server says to the main panel's
// question. Anybody else gets nothing: "ok" is false.
func AnswerServeCheck(r *http.Request, host string) (answer any, ok bool) {
	b, err := base64.RawURLEncoding.DecodeString(r.Header.Get(CheckHeader))
	var a serveAsk
	if err != nil || json.Unmarshal(b, &a) != nil || !strings.EqualFold(a.Name, host) || PlannedLinks == nil {
		return nil, false
	}
	pub, err := x509.ParsePKIXPublicKey(a.Key)
	key, isKey := pub.(ed25519.PublicKey)
	if err != nil || !isKey || !ed25519.Verify(key, []byte(checkAsk+a.Nonce+"\x00"+a.Name), a.Sig) {
		return nil, false
	}
	sum := sha256.Sum256(a.Key)
	pin := base64.RawURLEncoding.EncodeToString(sum[:])
	says := serveSays{Nonce: a.Nonce, Links: linksHash(PlannedLinks(host))}
	var mine ed25519.PrivateKey
	if id := LoadNodeIdentity(); id != nil {
		if id.Pin != pin || !MirrorOn() {
			return nil, false
		}
		pair, err := tls.LoadX509KeyPair(filepath.Join(nodeDir(), "cert.pem"), filepath.Join(nodeDir(), "key.pem"))
		if err != nil {
			return nil, false
		}
		says.Who = id.NodeID
		mine, _ = pair.PrivateKey.(ed25519.PrivateKey)
	} else {
		pair, own, err := (&ClusterService{}).ControllerTLS()
		if err != nil || own != pin {
			return nil, false
		}
		mine, _ = pair.PrivateKey.(ed25519.PrivateKey)
	}
	if mine == nil {
		return nil, false
	}
	says.Sig = ed25519.Sign(mine, says.text())
	return says, true
}

// askSub puts the question to a subscription server: the one at ip, or whichever
// the name leads to.
func askSub(ctx context.Context, base, header, ip string) ([]byte, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	u.Path += checkSubPath
	d := &net.Dialer{Timeout: 6 * time.Second}
	c := &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if ip != "" {
				_, port, _ := net.SplitHostPort(addr)
				addr = net.JoinHostPort(ip, port)
			}
			return d.DialContext(ctx, network, addr)
		}}}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	r.Header.Set(CheckHeader, header)
	resp, err := c.Do(r)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // without the secret path
			err = ue.Err
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 256<<10))
}

// ServeLine is one thing that was looked at.
type ServeLine struct {
	What string   `json:"what"` // backup, ns, public, entry, ipv6
	Name string   `json:"name,omitempty"`
	OK   bool     `json:"ok"`
	Soft bool     `json:"soft,omitempty"` // says something, stops nothing
	IPs  []string `json:"ips,omitempty"`
	Err  string   `json:"err,omitempty"` // old, content, silent, notAsked, or the words of the network
}

// serveCheck knows what a right answer is.
type serveCheck struct {
	cs     *ClusterService
	base   string
	name   string
	header string
	nonce  string
	want   int // who the name has to lead to
	node   *model.Node
	mains  []string // addresses of the main server
	links  string
	to     string // the address of the one it has to lead to
}

func (s *ClusterService) newServeCheck(st Serve) (*serveCheck, error) {
	m := mirrorNode()
	if m == nil {
		return nil, ErrServeNoBackup
	}
	u, err := subAddress(st.Name)
	if err != nil {
		return nil, err
	}
	c := &serveCheck{cs: s, base: u.String(), name: st.Name, node: m, to: nodeEndpoint(m), want: m.Id, links: linksHash(PlannedLinks(st.Name))}
	self, _ := (&TunnelService{}).endpointOf(0)
	c.mains = []string{self, mainAddress()}
	if st.Step == serveBack {
		c.want, c.to = 0, mainAddress()
	}
	c.header, c.nonce, err = s.newAsk(st.Name)
	return c, err
}

// right reads an answer that came from ip. It has to be from the server the name
// should lead to, by whatever way it came: the other one's answer passed on by a
// proxy or over IPv6 is still the other one's.
func (c *serveCheck) right(body []byte, nonce, ip string) error {
	var a serveSays
	if json.Unmarshal(body, &a) != nil || a.Nonce != nonce {
		return errors.New("other") // some other website
	}
	var key ed25519.PublicKey
	if a.Who == 0 {
		pair, _, err := c.cs.ControllerTLS()
		if err != nil {
			return err
		}
		k, _ := pair.PrivateKey.(ed25519.PrivateKey)
		key = k.Public().(ed25519.PublicKey)
	} else if a.Who == c.node.Id {
		b, _ := base64.StdEncoding.DecodeString(c.node.PublicKey)
		key = b
	}
	if len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, a.text(), a.Sig) {
		return errors.New("other")
	}
	if a.Who != c.want {
		return errors.New("old") // the server the name should leave
	}
	if a.Links != c.links {
		return errors.New("content")
	}
	return nil
}

func (c *serveCheck) ask(ctx context.Context, ip string) error {
	b, err := askSub(ctx, c.base, c.header, ip)
	if err != nil {
		return err
	}
	return c.right(b, c.nonce, ip)
}

// where names are looked up; the tests have their own
var publicResolvers = []string{"1.1.1.1:53", "8.8.8.8:53"}

func lookupAt(ctx context.Context, server, name string) (v4, v6 []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, server)
	}}
	ips, err := r.LookupIP(ctx, "ip", name+".")
	for _, ip := range ips {
		if ip.To4() != nil {
			v4 = append(v4, ip.String())
		} else {
			v6 = append(v6, ip.String())
		}
	}
	slices.Sort(v4)
	return v4, v6, err
}

// nameServersOf asks for the servers that know the name first hand.
func nameServersOf(ctx context.Context, name string) []string {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for zone := name; strings.Contains(zone, "."); _, zone, _ = strings.Cut(zone, ".") {
		for _, server := range publicResolvers {
			r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, server)
			}}
			ns, err := r.LookupNS(ctx, zone+".")
			if err != nil || len(ns) == 0 {
				continue
			}
			var out []string
			for _, n := range ns[:min(2, len(ns))] {
				if ip, _, err := lookupAt(ctx, server, strings.TrimSuffix(n.Host, ".")); err == nil && len(ip) > 0 {
					out = append(out, net.JoinHostPort(ip[0], "53"))
				}
			}
			return out
		}
	}
	return nil
}

// look checks everything once.
func (c *serveCheck) look(ctx context.Context) []ServeLine {
	word := func(err error) string {
		if err == nil {
			return ""
		}
		return truncateRunes(err.Error(), 200)
	}
	err := c.ask(ctx, c.to)
	what := "backup"
	if c.want == 0 {
		what = "main"
	}
	lines := []ServeLine{{What: what, OK: err == nil, IPs: []string{c.to}, Err: word(err)}}
	asked := map[string]error{c.to: err}
	six := map[string]bool{}
	see := func(what, name, server string) {
		v4, v6, err := lookupAt(ctx, server, c.name)
		l := ServeLine{What: what, Name: name, IPs: v4, OK: err == nil && len(v4) > 0, Err: word(err)}
		for _, ip := range v4 {
			if _, ok := asked[ip]; !ok {
				asked[ip] = c.ask(ctx, ip)
			}
			if asked[ip] != nil {
				l.OK, l.Err = false, word(asked[ip])
			}
			if slices.Contains(c.mains, ip) && c.want != 0 {
				l.OK, l.Err = false, "old"
			}
		}
		for _, ip := range v6 {
			six[ip] = true
		}
		lines = append(lines, l)
	}
	if ns := nameServersOf(ctx, c.name); len(ns) > 0 {
		for _, s := range ns {
			see("ns", "", s)
		}
	}
	for _, s := range publicResolvers {
		see("public", strings.TrimSuffix(s, ":53"), s)
	}
	for ip := range six { // apps prefer it where it works
		if err := c.ask(ctx, ip); err != nil {
			lines = append(lines, ServeLine{What: "ipv6", IPs: []string{ip}, Err: word(err)})
		}
	}
	return lines
}

// ---------- the servers in Iran look too ----------

type serveOrder struct {
	Base   string `json:"base"`
	Header string `json:"header"`
	Name   string `json:"name"`
}

type serveSeen struct {
	Nonce string          `json:"n"` // of the question it answers
	IPs   []string        `json:"ips,omitempty"`
	Says  json.RawMessage `json:"says,omitempty"`
	Err   string          `json:"err,omitempty"`
}

// serveEyes is what the entry servers saw last, on the main panel.
type serveEyes struct {
	mu    sync.Mutex
	order *serveOrder
	nonce string
	at    time.Time
}

var eyes serveEyes

// orderFor is the question for an entry server, or nil when nothing moves.
func (e *serveEyes) orderFor(n *model.Node) *serveOrder {
	st := loadServe()
	if n.Role != "entry" || st.Step == "" {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.order == nil || e.order.Name != st.Name || time.Since(e.at) > 30*time.Minute {
		cs := &ClusterService{}
		h, nonce, err := cs.newAsk(st.Name)
		u, err2 := subAddress(st.Name)
		if err != nil || err2 != nil {
			return nil
		}
		e.order, e.nonce, e.at = &serveOrder{Base: u.String(), Header: h, Name: st.Name}, nonce, time.Now()
	}
	return e.order
}

func (e *serveEyes) lines(c *serveCheck) []ServeLine {
	e.mu.Lock()
	nonce := e.nonce
	e.mu.Unlock()
	var ns []model.Node
	database.GetDB().Where("status = ? AND role = ?", "active", "entry").Order("id").Find(&ns)
	out := []ServeLine{}
	for _, n := range ns {
		l := ServeLine{What: "entry", Name: n.Name}
		var info struct {
			Serve *serveSeen      `json:"serve"`
			Net   json.RawMessage `json:"net"` // from the same version on
		}
		_ = json.Unmarshal([]byte(n.Info), &info)
		switch v := info.Serve; {
		case time.Since(time.Unix(n.LastSeen, 0)) > 90*time.Second:
			l.Soft, l.Err = true, "silent"
		case info.Net == nil:
			l.Soft, l.Err = true, "notAsked" // an older version
		case v == nil || v.Nonce != nonce:
			l.Err = "wait"
		case v.Err != "":
			l.IPs, l.Err = v.IPs, v.Err
		default:
			l.IPs = v.IPs
			ip := ""
			if len(v.IPs) == 1 {
				ip = v.IPs[0]
			}
			if err := c.right(v.Says, nonce, ip); err != nil {
				l.Err = err.Error()
			} else {
				l.OK = true
			}
		}
		out = append(out, l)
	}
	return out
}

// serveLook answers the order on an entry server, one look per heartbeat.
type serveLook struct {
	mu   sync.Mutex
	busy bool
	seen *serveSeen
}

var ownLook serveLook

func (l *serveLook) get() *serveSeen {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen
}

func (l *serveLook) obey(o *serveOrder) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if o == nil {
		l.seen = nil
		return
	}
	if l.busy {
		return
	}
	l.busy = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		v := &serveSeen{}
		if b, err := base64.RawURLEncoding.DecodeString(o.Header); err == nil {
			var a serveAsk
			_ = json.Unmarshal(b, &a)
			v.Nonce = a.Nonce
		}
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", o.Name)
		for _, ip := range ips {
			v.IPs = append(v.IPs, ip.String())
		}
		if err == nil {
			var b []byte
			if b, err = askSub(ctx, o.Base, o.Header, ""); err == nil {
				if v.Says = b; !json.Valid(b) || len(b) > 4<<10 {
					v.Says, err = nil, errors.New("other")
				}
			}
		}
		if err != nil {
			v.Err = truncateRunes(err.Error(), 200)
		}
		l.mu.Lock()
		l.seen, l.busy = v, false
		l.mu.Unlock()
	}()
}

// ---------- what the page shows ----------

// ServeView is everything the page needs.
type ServeView struct {
	Serve
	Main   string        `json:"main"`
	Backup string        `json:"backup"`
	Node   string        `json:"node"`
	Named  string        `json:"named"` // from the settings, "" if the owner has to say it
	Raw    bool          `json:"raw"`   // the settings have an IP there: that link cannot be kept
	Ready  string        `json:"ready"` // "" or why the backup is not
	Lines  []ServeLine   `json:"lines"`
	Done   bool          `json:"done"`
	People ServePeople   `json:"people"`
	Entry  []EntryBudget `json:"entry"`
	Hand   *HandView     `json:"hand,omitempty"`   // the backup becomes the main server
	Former bool          `json:"former,omitempty"` // it did: this one is the backup now
}

// ServePeople counts each person once: where they were seen since the switch.
type ServePeople struct {
	All    int64 `json:"all"`
	Backup int64 `json:"backup"` // on the backup, whatever else
	Entry  int64 `json:"entry"`  // else through a server in Iran
	Unseen int64 `json:"unseen"` // else: not seen yet, which says nothing more
}

func (s *ClusterService) ServeView() (v ServeView, err error) {
	v.Serve = loadServe()
	v.Main, v.Named, v.Lines, v.Hand = mainAddress(), ServeName(), []ServeLine{}, loadHand(database.GetDB()).view()
	v.Former = LoadNodeIdentity() != nil
	if u, err := subAddress("a.b"); err == nil {
		v.Raw = !isName(u.Hostname())
	}
	m, why := backupReady()
	if m != nil {
		v.Backup, v.Node = nodeEndpoint(m), m.Name
	}
	if why != nil {
		v.Ready = why.Error()
	}
	if v.Entry, err = budgets(); err != nil {
		return v, err
	}
	if v.Step == "" {
		return v, nil
	}
	return v, database.GetDB().Raw(`SELECT COUNT(*) AS "all", COALESCE(SUM(backup_at >= @since), 0) AS backup,
		COALESCE(SUM(backup_at < @since AND entry_at >= @since), 0) AS entry, COALESCE(SUM(backup_at < @since AND entry_at < @since), 0) AS unseen
		FROM people WHERE enable = 1`, map[string]any{"since": v.Since}).Scan(&v.People).Error
}

// CheckServe looks whether the name leads where it should, from here and from
// every entry server. Only when all of them agree the step is done.
func (s *ClusterService) CheckServe(ctx context.Context) (v ServeView, err error) {
	st := loadServe()
	if st.Step == "" || PlannedLinks == nil {
		return s.ServeView()
	}
	c, err := s.newServeCheck(st)
	if err != nil {
		return v, err
	}
	lines := append(c.look(ctx), eyes.lines(c)...)
	done := !slices.ContainsFunc(lines, func(l ServeLine) bool { return !l.OK && !l.Soft })
	if done && st.Step != serveOn {
		if err := s.serveDone(st); err != nil {
			return v, err
		}
	}
	if v, err = s.ServeView(); err != nil {
		return v, err
	}
	v.Lines, v.Done = lines, done
	return v, nil
}

func (s *ClusterService) serveDone(seen Serve) error {
	serveMu.Lock()
	defer serveMu.Unlock()
	st := loadServe()
	if st.Step != seen.Step || st.Since != seen.Since {
		return nil // something else was pressed meanwhile
	}
	if st.Step == serveDNS {
		st.Step = serveOn
		logger.Info("serving from the backup: the subscription leads there from everywhere")
		return writeTx(st.save)
	}
	if err := writeTx(Serve{}.save); err != nil {
		return err
	}
	logger.Info("the main server serves again")
	if m := mirrorNode(); m != nil && st.Was == mirrorSleep && m.Mirror == mirrorLive {
		return s.SetMirror(m.Id, mirrorSleep)
	}
	return nil
}

// seenOn notes who uses the backup or an entry server while the panel shows it.
func seenOn(column string, where string, args ...any) {
	if loadServe().Step == "" {
		return
	}
	if err := database.GetDB().Exec("UPDATE people SET "+column+" = ? WHERE id IN (SELECT person_id FROM client_traffics WHERE "+where+")",
		append([]any{time.Now().Unix()}, args...)...).Error; err != nil {
		logger.Debug("serving from the backup: ", err)
	}
}

var entrySeen atomic.Int64

// noteEntryPeople runs with every look at who is online, and does its work once
// a minute.
func noteEntryPeople(users []xray.OnlineUserInfo) {
	now := time.Now().Unix()
	if last := entrySeen.Load(); len(users) == 0 || now-last < 60 || !entrySeen.CompareAndSwap(last, now) {
		return
	}
	emails := make([]string, 0, len(users))
	for _, u := range users {
		emails = append(emails, u.Email)
	}
	seenThroughEntry(emails)
}

// seenByUse takes those who used something on the backup: a short visit is over
// before anybody asks who is online.
func seenByUse(usage map[string]mirrorCount) {
	ids := []int{}
	for k, u := range usage {
		if u.Id > 0 && strings.HasPrefix(k, "c:") {
			ids = append(ids, u.Id)
		}
	}
	if len(ids) > 0 {
		seenOn("backup_at", "id IN ?", ids)
	}
}

// seenThroughEntry takes the people online here whose config only opens at the
// end of a tunnel.
func seenThroughEntry(emails []string) {
	if len(emails) == 0 || loadServe().Step == "" {
		return
	}
	var ids []int
	var ins []model.Inbound
	var ports []int
	db := database.GetDB()
	db.Select("id", "listen", "port").Find(&ins)
	db.Model(&model.Relay{}).Where("exit_node = 0 AND enable = ?", true).Pluck("target_port", &ports)
	for _, in := range ins {
		ip := net.ParseIP(strings.TrimSpace(in.Listen))
		if ip != nil && ip.IsPrivate() && slices.Contains(ports, in.Port) {
			ids = append(ids, in.Id)
		}
	}
	if len(ids) > 0 {
		seenOn("entry_at", "email IN ? AND inbound_id IN ?", emails, ids)
	}
}
