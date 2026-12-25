package service

// A server abroad that opens connections to Iran shows its address there, to
// the very people who look for such servers; the same goes for China and Russia.
// A routing rule can close a whole country: the names by a list of its sites,
// the rest by address. Two things must hold for such a rule to keep its word, and they are seen to here.

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/util/json_util"
	"github.com/alireza0/x-ui/xray"
)

// the ready-made rules on the Routing page that go by what a connection carries
// or which site it is for
const (
	torrentRuleTag = "torrents"
	harmRuleTag    = "harmful"
)

// the addresses of the countries that have a ready-made rule
var countryIPs = []string{"ext:geoip_ir.dat:ir", "geoip:ir", "geoip:cn", "geoip:ru"}

// closedIPs finds the admin's rules that close the addresses of a country for
// everybody and returns how they name them.
func closedIPs(rules []any, blackholes []string) []string {
	var found []string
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
			if s, _ := ip.(string); slices.Contains(countryIPs, strings.ToLower(s)) && !slices.Contains(found, s) {
				found = append(found, s)
			}
		}
	}
	slices.Sort(found)
	return found
}

func adminRules() ([]any, []string) {
	rules, err := (&RoutingRuleService{}).dbRules()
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

// closeCountries also refuses a connection whose name turns out to live in one
// of the closed countries. The
// rules only see a name there; the address is known when the connection is made.
func closeCountries(outs []xray.OutboundConfig) {
	ips := closedIPs(adminRules())
	if len(ips) == 0 {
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
		m["finalRules"] = append([]any{map[string]any{"action": "block", "ip": ips}}, old...)
		if b, err := json.Marshal(m); err == nil {
			outs[i].Settings = json_util.RawMessage(b)
		}
	}
}

// runningOutbound is an outbound the way the running core should have it.
func runningOutbound(o *model.Outbound) *xray.OutboundConfig {
	l := []xray.OutboundConfig{*o.GenXrayOutboundConfig()}
	closeCountries(l)
	return &l[0]
}

// sniffingWanted reports whether something goes by the site a connection is
// for, or by what it carries.
func sniffingWanted() bool {
	if AdFilter.On() || AdultFilter.On() {
		return true
	}
	rules, holes := adminRules()
	return len(closedIPs(rules, holes)) > 0 || slices.ContainsFunc(rules, func(r any) bool {
		m, _ := r.(map[string]any)
		return m["ruleTag"] == torrentRuleTag || m["ruleTag"] == harmRuleTag
	})
}
