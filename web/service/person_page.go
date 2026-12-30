package service

import (
	"net"
	"strings"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

// NameOf is asked with every refresh of an app, so it looks at one row only.
func (s *PersonService) NameOf(subID string) string {
	var p model.Person
	if subID == "" || database.GetDB().Select("name").Where("sub_id = ?", subID).Limit(1).Find(&p).Error != nil {
		return ""
	}
	return p.Name
}

// BySub is the person a subscription belongs to, as the panel shows them, or
// nil when nobody has it.
func (s *PersonService) BySub(subID string) (*PersonView, error) {
	personMu.Lock()
	defer personMu.Unlock()
	if subID == "" {
		return nil, nil
	}
	if err := s.adopt(); err != nil {
		return nil, err
	}
	var p model.Person
	if err := database.GetDB().Where("sub_id = ?", subID).First(&p).Error; err != nil {
		if database.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	_, _, members, err := s.load()
	if err != nil {
		return nil, err
	}
	v := withConfigs(PersonView{Person: p, Configs: []PersonConfig{}, Active: true}, members[p.SubID])
	in := v.input() // limits the configs still have for themselves count together
	v.Total, v.ExpiryTime = in.Total, in.ExpiryTime
	return &v, nil
}

// ShareHost is the address that belongs into links when a subscription was
// asked for at host: this server's own one, also when the request came in
// through another server of the network.
func ShareHost(host string) string {
	cs := &ClusterService{}
	if net.ParseIP(host) == nil || !cs.Enabled() {
		return host
	}
	var nodes []model.Node
	if database.GetDB().Where("status = ?", "active").Find(&nodes).Error != nil {
		return host
	}
	for _, n := range nodes {
		addr, _ := (&TunnelService{}).endpointOf(n.Id)
		if host == addr || host == strings.TrimSpace(n.Address) {
			if own := cs.Host(); own != "" {
				return own
			}
		}
	}
	return host
}
