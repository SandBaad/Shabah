package service

import (
	"encoding/json"
	"net"
	"strings"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

// InboundTunnel says that users reach an inbound of this server through another one.
type InboundTunnel struct {
	Inbound int    `json:"inbound"`
	Name    string `json:"name"` // the server they connect to
	Address string `json:"address"`
	Port    int    `json:"port"`
	State   string `json:"state"` // up | down | off | waiting
}

// InboundTunnels lists the inbounds that a route of the server network leads to.
func (s *RelayService) InboundTunnels() ([]InboundTunnel, error) {
	out := []InboundTunnel{}
	rs, err := s.List()
	if err != nil || len(rs) == 0 {
		return out, err
	}
	var ins []model.Inbound
	if err := database.GetDB().Select("id", "port", "listen").Find(&ins).Error; err != nil {
		return nil, err
	}
	for _, r := range rs {
		if r.ExitNode != 0 {
			continue
		}
		xa := ""
		var p model.TunnelPair
		if r.Mode != "direct" && database.GetDB().Where("entry_node = ? AND exit_node = 0", r.EntryNode).First(&p).Error == nil {
			_, xa, _ = pairAddrs(p.Net)
		}
		t := InboundTunnel{Port: r.ListenPort}
		t.Name, t.Address, t.State = s.entryOf(r)
		for _, in := range ins {
			listen := strings.TrimSpace(in.Listen)
			ip := net.ParseIP(listen)
			if in.Port != r.TargetPort || listen != "" && listen != xa && (ip == nil || !ip.IsUnspecified()) {
				continue
			}
			t.Inbound = in.Id
			out = append(out, t)
		}
	}
	return out, nil
}

// entryOf names the server where a route begins, and how the route is doing.
func (s *RelayService) entryOf(r model.Relay) (name, address, state string) {
	var n model.Node
	if database.GetDB().First(&n, r.EntryNode).Error != nil {
		return "", "", "down"
	}
	address, _ = (&TunnelService{}).endpointOf(r.EntryNode)
	if !r.Enable {
		return n.Name, address, "off"
	}
	if r.Issue != "" || time.Since(time.Unix(n.LastSeen, 0)) > nodeOnlineFor {
		return n.Name, address, "down"
	}
	var info struct {
		Relays []RelayStatus `json:"relays"`
	}
	_ = json.Unmarshal([]byte(n.Info), &info)
	for _, st := range info.Relays {
		switch {
		case st.ID != r.Id:
		case st.Error != "":
			return n.Name, address, "down"
		case st.Listening:
			return n.Name, address, "up"
		}
	}
	return n.Name, address, "waiting" // told to the server, not reported back yet
}
