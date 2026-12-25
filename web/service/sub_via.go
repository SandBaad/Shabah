package service

import (
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

var (
	ErrSubViaOwn = errors.New("the subscription has its own domain, certificate or listen address")
	ErrSubViaOff = errors.New("subscriptions are off")
)

// viaRelay is the route the panel looks after for subscriptions, or nil.
func (s *RelayService) viaRelay() *model.Relay {
	id, _ := (&SettingService{}).getInt("subViaRelay")
	if id == 0 {
		return nil
	}
	var r model.Relay
	if database.GetDB().First(&r, id).Error != nil {
		return nil
	}
	return &r
}

// SubVia is the server subscriptions are fetched through, 0 for this one.
func (s *RelayService) SubVia() int {
	if r := s.viaRelay(); r != nil {
		return r.EntryNode
	}
	return 0
}

// SetSubVia lets clients fetch their subscription from another server of the
// network, which passes the request on through the tunnel. The links then
// carry that server's address.
func (s *RelayService) SetSubVia(node int) error {
	set := &SettingService{}
	port := set.publicSubPort()
	addr := ""
	if node > 0 {
		if port == 0 {
			return ErrSubViaOff
		}
		for _, k := range []string{"subCertFile", "subDomain", "subListen"} {
			if v, _ := set.getString(k); strings.TrimSpace(v) != "" && v != "0.0.0.0" && v != "::" {
				return ErrSubViaOwn
			}
		}
		var err error
		if addr, err = (&TunnelService{}).endpointOf(node); err != nil {
			return err
		}
		if addr == "" {
			return ErrTunnelEndpoint
		}
	}
	listen := port
	old := s.viaRelay()
	if node > 0 {
		var err error
		if listen, err = s.freeEntryPort(node, port, old); err != nil {
			return err
		}
	}
	if old != nil {
		if node > 0 && old.EntryNode == node && old.ListenPort == listen && old.TargetPort == port && old.Enable {
			return set.shareSubVia(addr, listen)
		}
		if err := s.Delete(old.Id); err != nil { // also takes the address back
			return err
		}
	}
	if node == 0 {
		return nil
	}
	r := &model.Relay{Remark: "subscription", EntryNode: node, ListenPort: listen, ExitNode: 0, TargetPort: port, Mode: "private", Enable: true}
	if err := s.Save(r); err != nil {
		return err
	}
	return errors.Join(set.setInt("subViaRelay", r.Id), set.shareSubVia(addr, listen))
}

func (s *SettingService) shareSubVia(addr string, port int) error {
	path, _ := s.GetSubPath()
	jsonPath, _ := s.GetSubJsonPath()
	base := "http://" + net.JoinHostPort(addr, strconv.Itoa(port))
	return errors.Join(s.setString("subURI", base+path), s.setString("subJsonURI", base+jsonPath))
}

// forgetSubVia is called for every deleted route: without this one the links
// carry this server's address again.
func (s *SettingService) forgetSubVia(relay int) {
	if id, _ := s.getInt("subViaRelay"); id == 0 || id != relay {
		return
	}
	_ = errors.Join(s.setInt("subViaRelay", 0), s.setString("subURI", ""), s.setString("subJsonURI", ""))
}

// KeepSubVia follows a changed port or path, and takes the route away when
// subscriptions are switched off.
func (s *RelayService) KeepSubVia() error {
	node := s.SubVia()
	if node == 0 {
		return nil
	}
	if (&SettingService{}).publicSubPort() == 0 {
		return s.SetSubVia(0)
	}
	return s.SetSubVia(node)
}

// ownPorts are the ports this server uses itself. The main panel is told, so
// that it does not put a route on one of them.
func ownPorts() []int {
	set := &SettingService{}
	out := []int{}
	if p, err := set.GetPort(); err == nil {
		out = append(out, p)
	}
	if on, _ := set.GetSubEnable(); on && !Slim() {
		p, _ := set.GetSubPort()
		out = append(out, p)
	}
	var in []int
	database.GetDB().Model(&model.Inbound{}).Where("enable = ?", true).Order("port").Limit(200).Pluck("port", &in)
	return append(out, in...)
}

// freeEntryPort is the port itself, or the next one the entry server does not
// use yet. A server from before 1.14.0 does not tell; the servers page then
// shows when the port is taken.
func (s *RelayService) freeEntryPort(node, port int, mine *model.Relay) (int, error) {
	var n model.Node
	if err := database.GetDB().First(&n, node).Error; err != nil {
		return 0, err
	}
	var info struct {
		Ports []int `json:"ports"`
	}
	_ = json.Unmarshal([]byte(n.Info), &info)
	var routes []model.Relay
	if err := database.GetDB().Where("entry_node = ?", node).Find(&routes).Error; err != nil {
		return 0, err
	}
	for _, r := range routes {
		if mine == nil || r.Id != mine.Id {
			info.Ports = append(info.Ports, r.ListenPort)
		}
	}
	for p := port; p <= min(port+50, 65535); p++ {
		if !slices.Contains(info.Ports, p) {
			return p, nil
		}
	}
	return 0, ErrRelayInUse
}
