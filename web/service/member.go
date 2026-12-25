package service

// An entry server of a network passes connections on to the main panel's
// servers and holds no configs. Its panel therefore has nothing to manage:
// configs, clients, rules and the core itself are left out, and only the main
// panel can allow it configs of its own. Less runs there, and less can be
// found there.

import (
	"errors"
	"strings"
	"sync/atomic"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
)

var (
	ErrMainManages = errors.New("this server only passes connections on; configs are made on the main panel")

	slimNow    atomic.Int32 // what the last look said: 0 unknown, 1 full, 2 slim
	onSlim     atomic.Pointer[func()]
	slimPrefix = []string{"inbound", "outbound", "routing", "xray", "clients", "reach", "lists", "live", "API/inbounds", "API/outbounds", "API/routing"}
)

// NoOwnConfigs reports whether the main panel lets this server have no configs of its own.
func NoOwnConfigs() bool {
	id := LoadNodeIdentity()
	if id == nil || id.Role != "entry" {
		return false
	}
	own, _ := (&SettingService{}).getString("nodeOwn")
	return own == "no"
}

// Slim reports whether this panel shows and runs only what an entry server
// needs. Configs from before it joined keep everything as it is.
func Slim() bool {
	if !NoOwnConfigs() {
		return false
	}
	var n int64
	return database.GetDB().Model(&model.Inbound{}).Count(&n).Error == nil && n == 0
}

// PanelSlim reports whether this panel shows one page instead of all: there is
// nothing to manage on a server that passes connections on, nor on a backup,
// which holds what the main panel gives it.
func PanelSlim() bool { return MirrorOn() || Slim() }

// OnSlimChange is called whenever this server becomes slim or stops being it.
func OnSlimChange(f func()) { onSlim.Store(&f) }

// LookSlim starts and stops what differs between the two.
func LookSlim() {
	now := int32(1)
	if Slim() {
		now = 2
	}
	was := slimNow.Swap(now)
	if was == now || was == 0 && now == 1 {
		return
	}
	if now == 2 {
		logger.Info("this server only passes connections on: Xray and the subscription server are not needed here")
	} else {
		logger.Info("this server may have configs of its own again")
	}
	isNeedXrayRestart.Store(true) // starts or stops the core
	(&FirewallService{}).SyncAsync()
	if f := onSlim.Load(); f != nil {
		go (*f)()
	}
}

// followOwn keeps what the main panel says about configs here. Older main
// panels say nothing, and nothing changes.
func followOwn(own *bool) {
	if own != nil {
		v := "no"
		if *own {
			v = "yes"
		}
		s := &SettingService{}
		if have, _ := s.getString("nodeOwn"); have != v {
			if err := s.setString("nodeOwn", v); err != nil {
				return
			}
		}
	}
	LookSlim()
}

func forgetOwn() {
	_ = (&SettingService{}).setString("nodeOwn", "")
	LookSlim()
}

// SlimHides reports whether an address below /xui/ has no place on a slim panel.
func SlimHides(path string) bool {
	for _, p := range slimPrefix {
		if rest, ok := strings.CutPrefix(path, p); ok && (rest == "" || rest[0] == '/' || rest[0] == 's' && len(rest) == 1) {
			return true
		}
	}
	return false
}

// MakesInbound reports whether a request would add a config.
func MakesInbound(path string) bool {
	switch path {
	case "inbound/add", "inbound/import", "API/inbounds/add", "API/inbounds/import":
		return true
	}
	return false
}

// SetOwn lets an entry server have configs of its own, or not.
func (s *ClusterService) SetOwn(id int, own bool) error {
	res := database.GetDB().Model(&model.Node{}).Where("id = ? AND role = ?", id, "entry").Update("own", own)
	if res.Error == nil && res.RowsAffected == 0 {
		return ErrNodeUnknown
	}
	return res.Error
}
