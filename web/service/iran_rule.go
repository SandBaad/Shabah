package service

// A server abroad that opens connections to Iran shows its address there, to
// the very people who look for such servers. A routing rule can close all of
// Iran: the names by a list of Iranian sites, the rest by address. Two things
// must hold for such a rule to keep its word, and they are seen to here.

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/util/json_util"
	"github.com/alireza0/x-ui/xray"
)

const torrentRuleTag = "torrents" // of the ready-made rule on the Routing page

var iranIPs = []string{"ext:geoip_IR.dat:ir", "geoip:ir"}

// iranRule finds the admin's rule that closes the addresses of Iran for
// everybody and returns how it names them, or "".
func iranRule(rules []any, blackholes []string) string {
	for _, r := range rules {
		m, _ := r.(map[string]any)
		out, _ := m["outboundTag"].(string)
		if !slices.Contains(blackholes, out) {
			continue
		}
		// with another condition it is a rule for some only
		some := false
		for k, v := range m {
			if l, ok := v.([]any); ok && len(l) == 0 || v == nil || v == "" {
				continue
			}
			some = some || !slices.Contains([]string{"type", "ruleTag", "ip", "outboundTag", "enabled", "domainMatcher"}, k)
		}
		if some {
			continue
		}
		ips, _ := m["ip"].([]any)
		for _, ip := range ips {
			if s, _ := ip.(string); slices.ContainsFunc(iranIPs, func(x string) bool { return strings.EqualFold(x, s) }) {
				return s
			}
		}
	}
	return ""
}

func adminRules() ([]any, []string) {
	rules, err := (&RoutingRuleService{}).BuildDbRulesArray()
	if err != nil {
		return nil, nil
	}
	var holes []string
	if outs, err := (&OutboundService{}).GetAllOutbounds(); err == nil {
		for _, o := range outs {
			if o.Protocol == "blackhole" {
				holes = append(holes, o.Tag)
			}
		}
	}
	return rules, holes
}

func iranClosed() bool { return iranRule(adminRules()) != "" }

// closeIran also refuses a connection whose name turns out to live in Iran. The
// rules only see a name there; the address is known when the connection is made.
func closeIran(outs []xray.OutboundConfig) {
	ip := iranRule(adminRules())
	if ip == "" {
		return
	}
	for i := range outs {
		if outs[i].Protocol != "freedom" {
			continue
		}
		m := map[string]any{}
		if len(outs[i].Settings) > 0 && json.Unmarshal(outs[i].Settings, &m) != nil {
			continue
		}
		old, _ := m["finalRules"].([]any)
		if m == nil {
			m = map[string]any{}
		}
		m["finalRules"] = append([]any{map[string]any{"action": "block", "ip": []string{ip}}}, old...)
		if b, err := json.Marshal(m); err == nil {
			outs[i].Settings = json_util.RawMessage(b)
		}
	}
}

// runningOutbound is an outbound the way the running core should have it.
func runningOutbound(o *model.Outbound) *xray.OutboundConfig {
	l := []xray.OutboundConfig{*o.GenXrayOutboundConfig()}
	closeIran(l)
	return &l[0]
}

// sniffingWanted reports whether something goes by the site a connection is
// for, or by what it carries.
func sniffingWanted() bool {
	if AdFilter.On() || AdultFilter.On() {
		return true
	}
	rules, holes := adminRules()
	return iranRule(rules, holes) != "" || slices.ContainsFunc(rules, func(r any) bool {
		m, _ := r.(map[string]any)
		return m["ruleTag"] == torrentRuleTag
	})
}
