package service

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"gorm.io/gorm"
)

// Control links: the join code carries a GRE link next to the main panel's
// address. The new server tries the address first; if that is filtered, the
// server network runs inside the link. Same rules as route tunnels: keyed, owned interfaces only,
// a key another tunnel to the same peer uses is refused.

var (
	ErrPeerIP     = errors.New("enter the public IPv4 of the new server")
	ErrPeerIsSelf = errors.New("this is the IP of this server itself; enter the IP of the new server")
)

// NewCtlLink reserves a control link to peerIP and returns it.
// peerIP "auto" leaves the address open: the new server fills in its own,
// and this server learns it from the first GRE packet that carries the key.
func (s *TunnelService) NewCtlLink(tx *gorm.DB, peerIP, codeHash string) (*model.CtlLink, error) {
	ip := net.ParseIP(peerIP)
	if peerIP == "auto" {
		ip = nil
	} else if ip == nil || ip.To4() == nil || !isPublicIPv4(ip) {
		return nil, ErrPeerIP
	}
	peer := ""
	if ip != nil {
		peer = ip.String()
	}
	cidr, err := s.freeNet(tx)
	if err != nil {
		return nil, err
	}
	l := &model.CtlLink{PeerIP: peer, CodeHash: codeHash, Net: cidr, Key: randomKey(), MTU: tunnelMTUDefault, CreatedAt: time.Now().Unix()}
	return l, tx.Create(l).Error
}

func isPublicIPv4(ip net.IP) bool {
	ip = ip.To4()
	return ip != nil && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() && !ip.IsMulticast()
}

// ctlSpec is one side of a control link.
func ctlSpec(l *model.CtlLink, self string, mainSide bool) (TunnelSpec, error) {
	e, x, err := pairAddrs(l.Net)
	if err != nil {
		return TunnelSpec{}, err
	}
	t := TunnelSpec{Pair: l.Id, Name: "shbc" + strconv.Itoa(l.Id), Key: l.Key, MTU: l.MTU}
	if mainSide {
		t.Local, t.Remote, t.Addr, t.Peer, t.Side = self, l.PeerIP, x, e, "exit"
	} else {
		t.Local, t.Remote, t.Addr, t.Peer, t.Side = l.PeerIP, self, e, x, "entry"
	}
	return t, nil
}

// ApplyCtlLinks keeps the main panel's side of every control link up.
func (s *TunnelService) ApplyCtlLinks() {
	var ls []model.CtlLink
	if err := database.GetDB().Order("id").Find(&ls).Error; err != nil {
		logger.Warning("control links: keeping the current links, cannot read them: ", err)
		return
	}
	if len(ls) == 0 {
		ctlLinks.Apply(nil)
		return
	}
	self, err := s.endpointOf(0)
	if err != nil || self == "" {
		logger.Warning("control links: this server's public IPv4 is not known; set it with: shabah setting -tunnelEndpoint <ip>")
		return
	}
	specs := make([]TunnelSpec, 0, len(ls))
	waiting := map[uint32]int{}
	for i := range ls {
		if ls[i].PeerIP == "" {
			if ls[i].NodeId == 0 {
				waiting[ls[i].Key] = ls[i].Id // address still to be learned
			}
			continue
		}
		if t, err := ctlSpec(&ls[i], self, true); err == nil {
			specs = append(specs, t)
		}
	}
	ctlLinks.Apply(specs)
	greLearner.watch(waiting)
}

// dropUnusedLink removes the link of a server that joined without it.
func dropUnusedLink(node int, from string) {
	db := database.GetDB()
	var l model.CtlLink
	if db.Where("node_id = ?", node).First(&l).Error != nil {
		return
	}
	_, n, err := net.ParseCIDR(l.Net)
	if ip := net.ParseIP(from); err != nil || ip == nil || n.Contains(ip) {
		return
	}
	if db.Delete(&l).Error == nil {
		go (&TunnelService{}).ApplyCtlLinks()
	}
}

// cleanupCtlLinks drops links whose code expired unused or whose server is gone.
func cleanupCtlLinks(db *gorm.DB) {
	// a link gets its code a moment after it is made: leave fresh ones alone
	db.Exec(`DELETE FROM ctl_links WHERE node_id = 0 AND created_at < ? AND code_hash NOT IN (SELECT code_hash FROM node_invites)`, time.Now().Add(-2*time.Minute).Unix())
	db.Exec(`DELETE FROM ctl_links WHERE node_id <> 0 AND node_id NOT IN (SELECT id FROM nodes WHERE status <> 'revoked')`)
}

// ---- node side ----

const ctlFile = "ctllink.json"

func saveNodeCtl(t *TunnelSpec) error {
	if t == nil {
		err := os.Remove(filepath.Join(nodeDir(), ctlFile))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	b, _ := json.Marshal(t)
	return writeSecret(ctlFile, b)
}

func loadNodeCtl() *TunnelSpec {
	b, err := os.ReadFile(filepath.Join(nodeDir(), ctlFile))
	if err != nil {
		return nil
	}
	var t TunnelSpec
	if json.Unmarshal(b, &t) != nil || validSpec(t) != nil {
		return nil
	}
	return &t
}

// applyNodeCtl brings the node's control link up (or removes it).
func applyNodeCtl(t *TunnelSpec) {
	if t == nil {
		ctlLinks.Apply(nil)
		return
	}
	ctlLinks.Apply([]TunnelSpec{*t})
}

// cleanupLeftCtl removes the link of a network this server left, if the panel
// stopped before the goodbye was over. A main panel's own links are not touched.
func cleanupLeftCtl() {
	if _, err := os.Stat(filepath.Join(nodeDir(), ctlLinks.manifest())); err != nil {
		return
	}
	var n int64
	if err := database.GetDB().Model(&model.CtlLink{}).Count(&n).Error; err != nil || n > 0 {
		return
	}
	dropNodeCtl()
}

// hasLocalIPv4 reports whether ip is configured on this server.
func hasLocalIPv4(ip string) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.String() == ip {
			return true
		}
	}
	return false
}

// ---- learning the new server's address ----

// greLearner reads GRE packets (a raw socket gets a copy of each) and, for a
// key that a waiting control link uses, records the sender as that link's
// peer. Only links whose code is unused and whose address is still open are
// watched, and only the first sender is taken.
type greLearn struct {
	mu      sync.Mutex
	keys    map[uint32]int
	started bool
}

var greLearner = &greLearn{keys: map[uint32]int{}}

func (g *greLearn) watch(keys map[uint32]int) {
	g.mu.Lock()
	g.keys = keys
	start := len(keys) > 0 && !g.started
	if start {
		g.started = true
	}
	g.mu.Unlock()
	if start {
		go g.run()
	}
}

func (g *greLearn) run() {
	c, err := net.ListenPacket("ip4:47", "0.0.0.0")
	if err == nil {
		logger.Info("control links: waiting for the new server's first GRE packet")
	}
	if err != nil {
		logger.Warning("control links: cannot read GRE packets to learn addresses: ", err)
		g.mu.Lock()
		g.started = false
		g.mu.Unlock()
		return
	}
	defer c.Close()
	buf := make([]byte, 2048)
	for {
		g.mu.Lock()
		idle := len(g.keys) == 0
		g.mu.Unlock()
		if idle {
			g.mu.Lock()
			g.started = false
			g.mu.Unlock()
			return
		}
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, from, err := c.ReadFrom(buf)
		if err != nil {
			continue
		}
		key, ok := greKey(buf[:n])
		if !ok {
			continue
		}
		g.mu.Lock()
		id, want := g.keys[key]
		if want {
			delete(g.keys, key)
		}
		g.mu.Unlock()
		if !want {
			continue
		}
		ip := net.ParseIP(from.String())
		if a, ok := from.(*net.IPAddr); ok {
			ip = a.IP
		}
		if ip == nil || !isPublicIPv4(ip) {
			continue
		}
		res := database.GetDB().Model(&model.CtlLink{}).Where("id = ? AND peer_ip = '' AND node_id = 0", id).Update("peer_ip", ip.String())
		if res.Error == nil && res.RowsAffected == 1 {
			logger.Infof("control links: new server reached us from %s; building our side of the link", ip)
			(&TunnelService{}).ApplyCtlLinks()
		}
	}
}

// greKey returns the key of a GRE packet (RFC 2890), if it has one.
func greKey(b []byte) (uint32, bool) {
	// a raw IPv4 socket may hand over the IP header too
	if len(b) > 20 && b[0]>>4 == 4 {
		b = b[int(b[0]&0x0f)*4:]
	}
	if len(b) < 8 {
		return 0, false
	}
	flags := uint16(b[0])<<8 | uint16(b[1])
	if flags&0x2000 == 0 { // K bit
		return 0, false
	}
	off := 4
	if flags&0x8000 != 0 { // checksum present
		off += 4
	}
	if len(b) < off+4 {
		return 0, false
	}
	return uint32(b[off])<<24 | uint32(b[off+1])<<16 | uint32(b[off+2])<<8 | uint32(b[off+3]), true
}
