package service

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"gorm.io/gorm"
)

// Control links: when a new server cannot reach the main panel directly
// (filtered TCP), the join code carries a GRE link and the server network
// runs inside it. Same rules as route tunnels: keyed, owned interfaces only,
// a key another tunnel to the same peer uses is refused.

var ErrPeerIP = errors.New("enter the public IPv4 of the new server")

// NewCtlLink reserves a control link to peerIP and returns it.
func (s *TunnelService) NewCtlLink(tx *gorm.DB, peerIP, codeHash string) (*model.CtlLink, error) {
	ip := net.ParseIP(peerIP)
	if ip == nil || ip.To4() == nil || !isPublicIPv4(ip) {
		return nil, ErrPeerIP
	}
	cidr, err := s.freeNet(tx)
	if err != nil {
		return nil, err
	}
	l := &model.CtlLink{PeerIP: ip.String(), CodeHash: codeHash, Net: cidr, Key: randomKey(), MTU: tunnelMTUDefault, CreatedAt: time.Now().Unix()}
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
	for i := range ls {
		if t, err := ctlSpec(&ls[i], self, true); err == nil {
			specs = append(specs, t)
		}
	}
	ctlLinks.Apply(specs)
}

// cleanupCtlLinks drops links whose code expired unused or whose server is gone.
func cleanupCtlLinks(db *gorm.DB) {
	db.Exec(`DELETE FROM ctl_links WHERE node_id = 0 AND code_hash NOT IN (SELECT code_hash FROM node_invites)`)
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
