package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/util/json_util"
	"github.com/alireza0/x-ui/xray"

	"go.uber.org/atomic"
)

var (
	p                 *xray.Process
	lock              sync.Mutex
	isNeedXrayRestart atomic.Bool
	result            string
)

var xrayClientKeys = map[string]struct{}{
	"email":    {},
	"id":       {},
	"password": {},
	"flow":     {},
	"method":   {},
	"auth":     {},
	"pass":     {},
	"reverse":  {},
}

var xrayWireguardPeerKeys = map[string]struct{}{
	"email":        {},
	"publicKey":    {},
	"preSharedKey": {},
	"allowedIPs":   {},
	"keepAlive":    {},
}

type XrayService struct {
	inboundService     InboundService
	outboundService    OutboundService
	routingRuleService RoutingRuleService
	settingService     SettingService
	xraySettingService XraySettingService
	xrayAPI            xray.XrayAPI
}

func (s *XrayService) IsXrayRunning() bool {
	return p != nil && p.IsRunning()
}

func (s *XrayService) GetXrayErr() error {
	if p == nil {
		return nil
	}

	err := p.GetErr()
	if err == nil {
		return nil
	}

	if runtime.GOOS == "windows" && err.Error() == "exit status 1" {
		// exit status 1 on Windows means that Xray process was killed
		// as we kill process to stop in on Windows, this is not an error
		return nil
	}

	return err
}

func (s *XrayService) GetXrayResult() string {
	if result != "" {
		return result
	}
	if s.IsXrayRunning() {
		return ""
	}
	if p == nil {
		return ""
	}

	result = p.GetResult()

	if runtime.GOOS == "windows" && result == "exit status 1" {
		// exit status 1 on Windows means that Xray process was killed
		// as we kill process to stop in on Windows, this is not an error
		return ""
	}

	return result
}

func (s *XrayService) GetXrayVersion() string {
	if p == nil {
		return "Unknown"
	}
	return p.GetVersion()
}

// ssServesServerKeyAlone reports whether a Shadowsocks inbound without users
// would accept anyone holding its server key: the multi-user Shadowsocks 2022
// methods fall back to a single-user server on that key. The legacy methods
// just serve nobody, and 2022-blake3-chacha20-poly1305, which has no
// multi-user mode, is meant to run on the key.
func ssServesServerKeyAlone(settings map[string]interface{}) bool {
	method, _ := settings["method"].(string)
	method = strings.ToLower(method)
	return strings.HasPrefix(method, "2022-") && method != "2022-blake3-chacha20-poly1305"
}

func RemoveIndex(s []interface{}, index int) []interface{} {
	return append(s[:index], s[index+1:]...)
}

func (s *XrayService) GetXrayConfig() (*xray.Config, error) {
	templateConfig, err := s.settingService.GetXrayConfigTemplate()
	if err != nil {
		return nil, err
	}

	xrayConfig := &xray.Config{}
	err = json.Unmarshal([]byte(templateConfig), xrayConfig)
	if err != nil {
		return nil, err
	}

	// own API port so Shabah can run beside 3x-ui or another x-ui
	if host, port, err := net.SplitHostPort(xrayConfig.API.Listen); err == nil && port == "62789" {
		xrayConfig.API.Listen = net.JoinHostPort(host, strconv.Itoa(s.settingService.XrayAPIPort()))
	}

	err = s.xraySettingService.ensureLocalLogFile(xrayConfig, false)
	if err != nil {
		return nil, err
	}

	s.inboundService.AddTraffic(nil, nil)

	inbounds, err := s.inboundService.GetAllInbounds()
	if err != nil {
		return nil, err
	}
	for _, inbound := range inbounds {
		if !inbound.Enable {
			continue
		}
		inboundConfig, include, err := coreInbound(inbound)
		if err != nil {
			return nil, err
		}
		if include {
			xrayConfig.InboundConfigs = append(xrayConfig.InboundConfigs, *inboundConfig)
		}
	}

	xrayConfig.OutboundConfigs = []xray.OutboundConfig{}

	outbounds, err := s.outboundService.GetAllOutbounds()
	if err != nil {
		return nil, err
	}
	for _, outbound := range outbounds {
		stream := map[string]any{}
		if outbound.StreamSettings != "" && json.Unmarshal([]byte(outbound.StreamSettings), &stream) == nil && xray.NormalizeStream(stream) {
			if sorted, err := json.Marshal(stream); err == nil {
				outbound.StreamSettings = string(sorted)
			}
		}
		outboundConfig := outbound.GenXrayOutboundConfig()
		xrayConfig.OutboundConfigs = append(xrayConfig.OutboundConfigs, *outboundConfig)
	}
	mergedRouting, err := s.mergeRoutingRules(xrayConfig.RouterConfig)
	if err != nil {
		return nil, err
	}
	closeCountries(xrayConfig.OutboundConfigs)
	xrayConfig.RouterConfig = clientRules(xrayConfig, mergedRouting)
	hearStrangers(xrayConfig)
	s.leaveOut(xrayConfig)

	return xrayConfig, nil
}

func (s *XrayService) mergeRoutingRules(routerConfig json_util.RawMessage) (json_util.RawMessage, error) {
	routing := map[string]interface{}{}
	if len(routerConfig) > 0 {
		json.Unmarshal(routerConfig, &routing)
	}
	// A routing script picks the outbound itself, and Xray-core refuses it
	// next to rules or a domain strategy, so the stored rules stay out of the
	// config while one is set.
	if script, _ := routing["script"].(string); script != "" {
		delete(routing, "rules")
		delete(routing, "domainStrategy")
	} else {
		ruleList, err := s.routingRuleService.BuildDbRulesArray()
		if err != nil {
			return nil, err
		}
		routing["rules"] = ruleList
	}
	b, err := json.Marshal(routing)
	if err != nil {
		return nil, err
	}
	return json_util.RawMessage(b), nil
}

func (s *XrayService) GetXrayTraffic() ([]*xray.Traffic, []*xray.ClientTraffic, error) {
	if !s.IsXrayRunning() {
		return nil, nil, errors.New("xray is not running")
	}
	if err := s.xrayAPI.Init(p.GetAPIAddr()); err != nil {
		return nil, nil, err
	}
	defer s.xrayAPI.Close()
	countersMu.Lock()
	defer countersMu.Unlock()
	traffics, clients, err := s.xrayAPI.GetTraffic(true)
	clients = slices.DeleteFunc(clients, func(t *xray.ClientTraffic) bool { return isCheckUser(t.Email) })
	if err == nil {
		settleSpeeds(traffics, clients)
	}
	return traffics, clients, err
}

// readCounters asks the core who is there, and keeps the speeds up to date on the way.
func (s *XrayService) readCounters() ([]xray.OnlineUserInfo, error) {
	countersMu.Lock()
	defer countersMu.Unlock()
	users, err := s.xrayAPI.GetUsersOnlineInfo()
	if err != nil {
		return nil, err
	}
	users = withoutChecks(users)
	realUsers(users)
	seen := make(map[string][2]int64, len(users))
	for i := range users {
		seen[users[i].Email] = [2]int64{users[i].Up, users[i].Down}
	}
	clientSpeed.look(seen, time.Now())
	if speedsWanted() {
		if in, err := s.xrayAPI.InboundCounters(); err == nil {
			inboundSpeed.look(in, time.Now())
		}
	}
	return users, nil
}

func (s *XrayService) RefreshOnlineUsersCache() error {
	if !s.IsXrayRunning() {
		ClearOnlineUsersCache()
		return nil
	}
	if err := s.xrayAPI.Init(p.GetAPIAddr()); err != nil {
		return err
	}
	defer s.xrayAPI.Close()

	users, err := s.readCounters()
	if err != nil {
		return err
	}
	markActivity(users, time.Now())
	seen := lookAtSockets(portsInUse(p.GetConfig()))
	markSpliced(users, seen)
	active := filterOnline(users, seen, time.Now())
	SetOnlineUsersCache(active)
	trackOnline(active, time.Now())
	noteEntryPeople(active)
	return nil
}

func (s *XrayService) GetOnlineUsers() []xray.OnlineUserInfo {
	return OnlineNow()
}

func (s *XrayService) RestartXray(isForce bool) error {
	lock.Lock()
	defer lock.Unlock()
	logger.Debug("restart xray, force:", isForce)
	if Slim() || MirrorAsleep() { // nothing here for it to do
		ClearOnlineUsersCache()
		if p != nil && p.IsRunning() {
			return p.Stop()
		}
		return nil
	}

	xrayConfig, err := s.GetXrayConfig()
	if err != nil {
		return err
	}

	if p != nil && p.IsRunning() {
		if !isForce && p.GetConfig().Equals(xrayConfig) {
			logger.Debug("It does not need to restart xray")
			return nil
		}
		p.Stop()
	}

	p = xray.NewProcess(xrayConfig)
	result = ""
	err = p.Start()
	if err != nil {
		return err
	}
	return nil
}

// applyFilters gives the running core the present rules of the site filters. Everything else in its
// rules stays: a change that needs a restart is not made here.
func (s *XrayService) applyFilters() error {
	if !lock.TryLock() {
		return nil // starting or stopping; the config will have it, or the next look
	}
	defer lock.Unlock()
	if p == nil || !p.IsRunning() {
		return nil
	}
	cfg := p.GetConfig()
	routing := map[string]any{}
	if err := json.Unmarshal(cfg.RouterConfig, &routing); err != nil {
		return err
	}
	if script, _ := routing["script"].(string); script != "" {
		return nil
	}
	rules := []any{}
	had := false
	old, _ := routing["rules"].([]any)
	for _, r := range old {
		m, _ := r.(map[string]any)
		if isFilterRule(m["ruleTag"]) {
			had = true
		} else if m["outboundTag"] == blockTag {
			rules = append(rules, r)
		}
	}
	filters := filterRules(old)
	lists := pinsNew.Swap(false)
	done := false
	defer func() {
		if lists && !done {
			pinsNew.Store(true) // once more at the next look
		}
	}()
	if len(filters) == 0 && !had && !lists {
		return nil
	}
	rules = append(rules, filters...)
	// the admin's own rules may have changed since the core started
	own, err := s.routingRuleService.BuildDbRulesArray()
	if err != nil {
		return err
	}
	routing["rules"] = append(rules, own...)
	next, err := json.Marshal(routing)
	if err != nil || bytes.Equal(next, cfg.RouterConfig) {
		done = err == nil
		return err
	}
	if err := s.xrayAPI.Init(p.GetAPIAddr()); err != nil {
		return err
	}
	defer s.xrayAPI.Close()
	var added []xray.OutboundConfig
	if len(filters) > 0 {
		for _, out := range filterOutbounds() {
			have, err := s.xrayAPI.HasOutbound(out.Tag)
			if err != nil {
				return err
			}
			if have {
				continue
			}
			b, _ := json.Marshal(out)
			if err := s.xrayAPI.AddOutbound(b); err != nil {
				return err
			}
			added = append(added, out)
		}
	}
	if err := s.xrayAPI.ReplaceRules(next); err != nil {
		return err
	}
	p.SetRouting(next, added...)
	done = true
	return nil
}

func (s *XrayService) StopXray() error {
	lock.Lock()
	defer lock.Unlock()
	logger.Debug("stop xray")
	ClearOnlineUsersCache()
	if s.IsXrayRunning() {
		return p.Stop()
	}
	return errors.New("xray is not running")
}

func (s *XrayService) SetToNeedRestart() {
	isNeedXrayRestart.Store(true)
}

func (s *XrayService) IsNeedRestartAndSetFalse() bool {
	return isNeedXrayRestart.CompareAndSwap(true, false)
}

// coreInbound turns a stored inbound into the config the core gets: no
// disabled clients, no panel-only keys, no share link settings. It reports
// whether the inbound goes to the core at all.
func coreInbound(inbound *model.Inbound) (*xray.InboundConfig, bool, error) {
	include := true
	// get settings clients
	settings := map[string]interface{}{}
	json.Unmarshal([]byte(inbound.Settings), &settings)
	if multiUser(inbound, settings) && sniffingWanted() {
		inbound.Sniffing = withSniffing(inbound.Sniffing)
	}
	clients, ok := settings["clients"].([]interface{})
	if ok {
		// check users active or not
		clientStats := inbound.ClientStats
		for _, clientTraffic := range clientStats {
			indexDecrease := 0
			for index, client := range clients {
				c := client.(map[string]interface{})
				if c["email"] == clientTraffic.Email {
					if !clientTraffic.Enable {
						clients = RemoveIndex(clients, index-indexDecrease)
						indexDecrease++
					}
				}
			}
		}

		// clear client config for additional parameters; an empty list, not
		// null, which the core reads as a single-user Shadowsocks server
		final_clients := []interface{}{}
		for _, client := range clients {

			c := client.(map[string]interface{})

			if c["enable"] != nil {
				if enable, ok := c["enable"].(bool); ok && !enable {
					continue
				}
			}
			allowedKeys := xrayClientKeys
			if inbound.Protocol == model.Wireguard {
				allowedKeys = xrayWireguardPeerKeys
			}
			for key := range c {
				if _, keep := allowedKeys[key]; !keep {
					delete(c, key)
				}
				if flow, ok := c["flow"].(string); ok && flow == "xtls-rprx-vision-udp443" {
					c["flow"] = "xtls-rprx-vision"
				}
			}
			final_clients = append(final_clients, interface{}(c))
		}

		// Shadowsocks 2022 with no users serves the server key alone, which
		// every user's link contains, so it is left out until one is enabled
		// again (adding that user through the API fails and restarts Xray).
		if len(final_clients) == 0 && inbound.Protocol == model.Shadowsocks && ssServesServerKeyAlone(settings) {
			logger.Info("inbound ", inbound.Tag, " left out: no enabled Shadowsocks 2022 user")
			include = false
		}
		// these two know their users only by password: without any, there is
		// nobody to serve
		if len(final_clients) == 0 && (inbound.Protocol == model.Hysteria || inbound.Protocol == model.Masque) {
			include = false
		}

		settings["clients"] = final_clients
		modifiedSettings, err := json.MarshalIndent(settings, "", "  ")
		if err != nil {
			return nil, false, err
		}

		inbound.Settings = string(modifiedSettings)
	}

	if len(inbound.StreamSettings) > 0 {
		// Unmarshal stream JSON
		var stream map[string]interface{}
		json.Unmarshal([]byte(inbound.StreamSettings), &stream)

		// Remove the "settings" field under "tlsSettings" and "realitySettings"
		tlsSettings, ok1 := stream["tlsSettings"].(map[string]interface{})
		realitySettings, ok2 := stream["realitySettings"].(map[string]interface{})
		if ok1 || ok2 {
			if ok1 {
				delete(tlsSettings, "settings")
			} else if ok2 {
				delete(realitySettings, "settings")
			}
		}

		delete(stream, "externalProxy")
		// Port hopping is client-only now; the range only feeds share links.
		xray.TakeUDPHop(stream)
		// a stream saved by an older panel may keep masks or placements
		// the core refuses
		xray.NormalizeStream(stream)
		noticeLost(stream)

		newStream, err := json.MarshalIndent(stream, "", "  ")
		if err != nil {
			return nil, false, err
		}
		inbound.StreamSettings = string(newStream)
	}

	return inbound.GenXrayInboundConfig(), include, nil
}

// noticeLost has the kernel ask a silent client now and then whether it is
// still there. The core turns that off, and the connection of a phone that
// lost its network without a word stayed open, and the phone online, for good.
// A client that is asleep answers. After about four minutes without an answer
// the connection ends. What the inbound itself says about it counts more.
func noticeLost(stream map[string]any) {
	switch network, _ := stream["network"].(string); network {
	case "kcp", "mkcp", "hysteria", "quic": // UDP
		return
	}
	sockopt, _ := stream["sockopt"].(map[string]any)
	if sockopt == nil {
		sockopt = map[string]any{}
	}
	for _, k := range []string{"tcpKeepAliveIdle", "tcpKeepAliveInterval"} {
		if v, _ := sockopt[k].(float64); v != 0 {
			return
		}
	}
	sockopt["tcpKeepAliveIdle"], sockopt["tcpKeepAliveInterval"] = 120, 15
	stream["sockopt"] = sockopt
}
