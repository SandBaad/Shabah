package service

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	mrand "math/rand"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/xray"
)

// ---------------------------------------------------------------------------
// Ways: how a private route's bytes travel between the entry and the exit.
//
// The keyed GRE tunnel is the first one. Four more stand by, each looking like
// something else on the wire, so that a filter which learns to stop one of
// them has not stopped the route:
//
//	cover  TLS to a real website (REALITY)
//	quic   QUIC with its packets scrambled and cut to random sizes
//	call   looks like the voice of an internet call (mKCP as SRTP)
//	ping   inside the answers and questions of ping (ICMP)
//
// In all four the exit calls the entry and the users' connections go back
// over that call, so the exit opens no new port to the world. They run in a
// core process of their own, one per tunnel: the core that serves clients is
// never restarted for them.
//
// The main panel makes the keys and picks the ports, different ones for every
// pair of servers. Which way is used is decided at the entry, by what it sees
// itself, so it also works while the main panel is away.
// ---------------------------------------------------------------------------

const (
	wayGRE   = "gre"
	wayCover = "cover"
	wayQuic  = "quic"
	wayCall  = "call"
	wayPing  = "ping"
)

// wayKinds in the order they are preferred when they do equally well.
var wayKinds = []string{wayGRE, wayCover, wayQuic, wayCall, wayPing}

var ErrWay = errors.New("unknown tunnel method")

// WaySpec is one side of one way. What only one side may know is left out of
// what the other one gets.
type WaySpec struct {
	Kind   string `json:"kind"`
	Port   int    `json:"port,omitempty"` // on the entry; none for ping
	ID     string `json:"id"`
	Secret string `json:"secret,omitempty"`
	Name   string `json:"name,omitempty"` // the site it looks like
	Priv   string `json:"priv,omitempty"` // entry only
	Pub    string `json:"pub,omitempty"`
	Short  string `json:"short,omitempty"`
	Cert   string `json:"cert,omitempty"` // entry only
	Key    string `json:"key,omitempty"`  // entry only
	Sum    string `json:"sum,omitempty"`  // hash of that certificate
}

// CarrySpec is one tunnel's ways, as a server must run them.
type CarrySpec struct {
	Pair   int       `json:"pair"`
	Side   string    `json:"side"`   // entry or exit
	Remote string    `json:"remote"` // public IPv4 of the other server
	Exit   string    `json:"exit"`   // the exit's tunnel address: all a way leads to
	Entry  string    `json:"entry"`
	Device string    `json:"device"`
	Echo   int       `json:"echo"` // where the exit answers checks
	Key    string    `json:"key"`  // signs them
	Smart  bool      `json:"smart"`
	Fixed  string    `json:"fixed,omitempty"`
	Main   int       `json:"main,omitempty"` // the exit is the main panel: port of its server network
	Ways   []WaySpec `json:"ways"`
}

// pairWays is what the main panel keeps for a pair.
type pairWays struct {
	Echo int       `json:"echo"`
	Key  string    `json:"key"`
	Ways []WaySpec `json:"ways"`
}

func SmartTunnels() bool {
	on, _ := (&SettingService{}).getBool("smartTunnel")
	return on
}

// SetSmart switches the automatic choice on or off for all tunnels.
func (s *TunnelService) SetSmart(on bool) error {
	if err := s.cs.settingService.setBool("smartTunnel", on); err != nil {
		return err
	}
	go (&RelayService{}).ApplySelf()
	return nil
}

// SetFixed picks the way a tunnel uses while the choice is not automatic.
func (s *TunnelService) SetFixed(pair int, way string) error {
	if !slices.Contains(wayKinds, way) {
		return ErrWay
	}
	if way == wayGRE {
		way = ""
	}
	if err := database.GetDB().Model(&model.TunnelPair{}).Where("id = ?", pair).Update("fixed", way).Error; err != nil {
		return err
	}
	go (&RelayService{}).ApplySelf()
	return nil
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// ports sites use; a way that looks like one belongs there. 443 comes last for
// TCP: the admin or a web server on the entry will want it sooner or later
var (
	webPorts  = []int{8443, 2053, 2083, 2087, 2096, 443}
	quicPorts = []int{443, 8443, 2053, 2083, 2087}
)

// pickWayPort finds a port on the entry that is free as far as anybody knows.
func pickWayPort(kind string, taken map[int]bool) int {
	switch kind {
	case wayCover, wayQuic:
		list := webPorts
		if kind == wayQuic {
			list = quicPorts
		}
		for _, p := range list {
			if !taken[p] {
				return p
			}
		}
	}
	for {
		// where calls have their sound
		if p := 16384 + 2*mrand.Intn(8000); !taken[p] {
			return p
		}
	}
}

func newWay(kind string, taken map[int]bool) (WaySpec, error) {
	w := WaySpec{Kind: kind, ID: randomUUID()}
	if kind != wayPing {
		w.Port = pickWayPort(kind, taken)
	}
	switch kind {
	case wayCover:
		k, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return w, err
		}
		w.Priv = base64.RawURLEncoding.EncodeToString(k.Bytes())
		w.Pub = base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes())
		w.Short = hex.EncodeToString(randomBytes(8))
	case wayQuic:
		w.Secret = hex.EncodeToString(randomBytes(16))
		var err error
		if w.Cert, w.Key, w.Sum, err = wayCert(); err != nil {
			return w, err
		}
	case wayCall, wayPing:
		w.Secret = hex.EncodeToString(randomBytes(16))
		dec, enc, err := vlessKeys()
		if err != nil {
			return w, err
		}
		w.Priv, w.Pub = dec, enc
	}
	return w, nil
}

// wayCert is a certificate nobody outside sees: the packets around it are scrambled.
func wayCert() (cert, key, sum string, err error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", "", err
	}
	t := &x509.Certificate{
		SerialNumber: new(big.Int).SetBytes(randomBytes(12)),
		Subject:      pkix.Name{CommonName: wayCertName},
		DNSNames:     []string{wayCertName},
		NotBefore:    time.Now().Add(-48 * time.Hour),
		NotAfter:     time.Now().AddDate(20, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &k.PublicKey, k)
	if err != nil {
		return "", "", "", err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return "", "", "", err
	}
	h := sha256.Sum256(der)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})), hex.EncodeToString(h[:]), nil
}

const wayCertName = "way.local"

var encLine = regexp.MustCompile(`"(decryption|encryption)":\s*"([^"]+)"`)

// vlessKeys asks the core for a pair of keys for its own encryption, whose key
// exchange a quantum computer cannot undo either.
var vlessKeys = func() (dec, enc string, err error) {
	out, err := exec.Command(xray.GetBinaryPath(), "vlessenc").Output()
	if err != nil {
		return "", "", fmt.Errorf("the core made no keys: %w", err)
	}
	for _, m := range encLine.FindAllStringSubmatch(string(out), 2) {
		if m[1] == "decryption" {
			dec = m[2]
		} else {
			enc = m[2]
		}
	}
	if dec == "" || enc == "" {
		return "", "", errors.New("the core made no keys")
	}
	return dec, enc, nil
}

// entrySide is what is known about an entry server's ports and surroundings.
type entrySide struct {
	Ports []int          `json:"ports"`
	Cover []string       `json:"cover"`
	Tun   []TunnelStatus `json:"tunnels"`
}

func entrySideOf(node int) entrySide {
	var e entrySide
	if node == 0 {
		e.Ports, e.Cover, e.Tun = ownPorts(), covers.good(), tunnels.Status() // the main server itself is the entry
	} else {
		var n model.Node
		if database.GetDB().First(&n, node).Error == nil {
			_ = json.Unmarshal([]byte(n.Info), &e)
		}
	}
	var listen []int
	database.GetDB().Model(&model.Relay{}).Where("entry_node = ?", node).Pluck("listen_port", &listen)
	e.Ports = append(e.Ports, listen...)
	return e
}

var (
	waysMu   sync.Mutex // one maker of keys at a time
	noKeysAt time.Time  // the core could not make keys; it is asked again later
)

// waysOf returns a pair's ways, made or repaired where needed: a port that is
// taken on the entry gives way to another one, and a site that the entry no
// longer reaches to one it does.
func (s *TunnelService) waysOf(p *model.TunnelPair) (*pairWays, error) {
	waysMu.Lock()
	defer waysMu.Unlock()
	var fresh model.TunnelPair
	if err := database.GetDB().First(&fresh, p.Id).Error; err != nil {
		return nil, err
	}
	var pw pairWays
	if fresh.Ways != "" && json.Unmarshal([]byte(fresh.Ways), &pw) != nil {
		pw = pairWays{}
	}
	was, _ := json.Marshal(pw)
	if pw.Echo == 0 {
		pw.Echo = 20000 + mrand.Intn(40000)
		pw.Key = hex.EncodeToString(randomBytes(24))
	}
	side := entrySideOf(p.EntryNode)
	taken := map[int]bool{s.cs.Port(): p.EntryNode == 0}
	for _, port := range side.Ports {
		taken[port] = true
	}
	// ways of the other tunnels of this entry
	var others []model.TunnelPair
	database.GetDB().Where("entry_node = ? AND id <> ?", p.EntryNode, p.Id).Find(&others)
	for _, o := range others {
		var ow pairWays
		if json.Unmarshal([]byte(o.Ways), &ow) == nil {
			for _, w := range ow.Ways {
				taken[w.Port] = true
			}
		}
	}
	busy, works, closed := map[string]bool{}, map[string]bool{}, filtered.of(p, side)
	for _, st := range side.Tun {
		if st.Pair == p.Id {
			for _, w := range st.Ways {
				busy[w.Kind], works[w.Kind] = w.Error == wayBusy, w.OK
			}
		}
	}
	for _, kind := range wayKinds[1:] {
		i := slices.IndexFunc(pw.Ways, func(w WaySpec) bool { return w.Kind == kind })
		if i < 0 {
			if time.Since(noKeysAt) < 10*time.Minute {
				continue
			}
			w, err := newWay(kind, taken)
			if err != nil {
				noKeysAt = time.Now()
				logger.Warning("tunnels: no ", kind, " way: ", err)
				continue
			}
			pw.Ways = append(pw.Ways, w)
			i = len(pw.Ways) - 1
		}
		w := &pw.Ways[i]
		if closed[kind] && w.Port > 0 {
			for _, port := range filtered.tried(p.Id, kind, w.Port) {
				taken[port] = true
			}
		}
		if w.Port > 0 && (taken[w.Port] || busy[kind]) {
			taken[w.Port] = true
			w.Port = pickWayPort(kind, taken)
		}
		if kind == wayCover && len(side.Cover) > 0 && !slices.Contains(side.Cover, w.Name) && !works[kind] {
			w.Name = side.Cover[mrand.Intn(len(side.Cover))]
		}
	}
	if now, _ := json.Marshal(pw); string(now) != string(was) {
		if err := database.GetDB().Model(&model.TunnelPair{}).Where("id = ?", p.Id).Update("ways", string(now)).Error; err != nil {
			return nil, err
		}
	}
	return &pw, nil
}

// A port can be closed somewhere between two servers while everything else
// passes: UDP 443 for one, on some lines to Iran. Nobody tells; the way just
// never works. So a way that has had no answer for long, while GRE does well,
// moves to another port, and to the next one later, less and less often.
type filteredPorts struct {
	mu   sync.Mutex
	ways map[string]*stuckWay // pair and kind
}

type stuckWay struct {
	since time.Time // without an answer; zero while it works
	seen  time.Time // the last look
	wait  time.Duration
	ports []int // given up one after the other
}

const wayStuckFor = 10 * time.Minute

var filtered = &filteredPorts{ways: map[string]*stuckWay{}}

func stuckKey(pair int, kind string) string { return fmt.Sprint(pair, " ", kind) }

// of returns the ways whose port should be changed now.
func (f *filteredPorts) of(p *model.TunnelPair, side entrySide) map[string]bool {
	out := map[string]bool{}
	i := slices.IndexFunc(side.Tun, func(t TunnelStatus) bool { return t.Pair == p.Id })
	if i < 0 {
		return out
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	now, t := time.Now(), side.Tun[i]
	// changing a port starts all ways of the tunnel again, so not while clients
	// are on one of them
	calm := t.Healthy && (t.Way == "" || t.Way == wayGRE)
	for _, w := range t.Ways {
		if w.Kind == wayGRE || w.Kind == wayPing {
			continue
		}
		k := stuckKey(p.Id, w.Kind)
		s := f.ways[k]
		if s == nil {
			s = &stuckWay{wait: wayStuckFor}
			f.ways[k] = s
		}
		switch {
		case w.OK:
			s.since, s.wait, s.ports = time.Time{}, wayStuckFor, nil
		case w.Error != "" || w.Wait || s.since.IsZero() || now.Sub(s.seen) > 5*time.Minute: // the last: nobody looked meanwhile
			s.since = now
		case calm && now.Sub(s.since) > s.wait:
			s.since, s.wait = now, min(2*s.wait, 6*time.Hour)
			out[w.Kind] = true
		}
		s.seen = now
	}
	return out
}

// tried adds a port that did not work and returns all of them, or starts over
// once every one of the usual ports had its turn.
func (f *filteredPorts) tried(pair int, kind string, port int) []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.ways[stuckKey(pair, kind)]
	if s == nil {
		return []int{port}
	}
	if len(s.ports) >= 4 {
		s.ports = nil
	}
	s.ports = append(s.ports, port)
	return slices.Clone(s.ports)
}

// CarriesFor lists the ways of the tunnels one server has a side of.
func (s *TunnelService) CarriesFor(node int) ([]CarrySpec, error) {
	specs, err := s.SpecsFor(node)
	if err != nil {
		return nil, err
	}
	smart := SmartTunnels()
	out := []CarrySpec{}
	for _, t := range specs {
		var p model.TunnelPair
		if err := database.GetDB().First(&p, t.Pair).Error; err != nil {
			return nil, err
		}
		pw, err := s.waysOf(&p)
		if err != nil {
			return nil, err
		}
		c := CarrySpec{Pair: t.Pair, Side: t.Side, Remote: t.Remote, Device: t.Name, Echo: pw.Echo, Key: pw.Key, Smart: smart, Ways: []WaySpec{}}
		c.Entry, c.Exit = t.Addr, t.Peer
		if t.Side == "exit" {
			c.Entry, c.Exit = t.Peer, t.Addr
		}
		if !smart {
			c.Fixed = p.Fixed
		}
		if p.ExitNode == 0 && s.cs.ListenAddrs()[0] == "" {
			c.Main = s.cs.Port()
		}
		for _, w := range pw.Ways {
			if !smart && w.Kind != p.Fixed || w.Kind == wayCover && w.Name == "" {
				continue
			}
			if t.Side == "exit" {
				w.Priv, w.Key, w.Cert = "", "", ""
			} else {
				w.Sum = ""
				if w.Kind != wayCover {
					w.Pub = ""
				}
			}
			c.Ways = append(c.Ways, w)
		}
		out = append(out, c)
	}
	return out, nil
}

func carriesEqual(a, b []CarrySpec) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// ---------------------------------------------------------------------------
// the site a way looks like
// ---------------------------------------------------------------------------

// coverNames are well-known sites. The entry tells which of them it reaches
// and can borrow the handshake of; the main panel takes one of those.
var coverNames = []string{
	"www.digikala.com", "divar.ir", "www.aparat.com", "www.filimo.com", "snapp.ir", "www.zoomit.ir", "www.varzesh3.com",
	"torob.com", "www.namnak.com", "www.isna.ir", "www.beytoote.com", "www.technolife.com", "cafebazaar.ir", "www.sheypoor.com",
	"www.samsung.com", "www.lenovo.com", "www.asus.com", "www.nvidia.com", "www.amd.com", "www.cisco.com", "www.logitech.com",
	"www.python.org", "www.debian.org", "www.php.net", "www.oracle.com", "www.intel.com",
}

type coverList struct {
	mu   sync.Mutex
	ok   []string
	next time.Time
	busy bool
}

var covers = &coverList{}

// good returns the sites found so far, and has them checked again now and then.
func (c *coverList) good() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.busy && time.Now().After(c.next) {
		c.busy = true
		go c.look()
	}
	return slices.Clone(c.ok)
}

// coverReport tells the main panel which sites this entry can look like.
func coverReport(id *NodeIdentity, tun []TunnelSpec) []string {
	if id.Role != "entry" || len(tun) == 0 {
		return nil
	}
	return covers.good()
}

func (c *coverList) look() {
	found := findCovers()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.busy = false
	if len(found) == 0 { // no internet right now, most likely
		c.next = time.Now().Add(5 * time.Minute)
		return
	}
	c.ok = found
	c.next = time.Now().Add(6*time.Hour + time.Duration(mrand.Intn(3600))*time.Second)
}

func splitPEM(s string) []string { return strings.Split(strings.TrimSpace(s), "\n") }
