package service

// Keeps the host firewall in step with the inbounds: when ufw is active, every
// enabled inbound's port is opened, and ports Shabah opened earlier for
// inbounds that no longer exist are closed again. Rules Shabah adds carry the
// comment "shabah-inbound", so rules the admin added by hand are never touched.

import (
	"encoding/json"
	"fmt"
	mrand "math/rand"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
)

const fwComment = "shabah-inbound"

var (
	fwMu sync.Mutex
	// any "ALLOW IN" rule; group 3 marks IPv6, group 4 is the comment
	fwGreLine  = regexp.MustCompile(`^\[\s*(\d+)\]\s+Anywhere\s+ALLOW IN\s+(\d+\.\d+\.\d+\.\d+)/gre\s*(?:#\s*(.*))?$`)
	fwRuleLine = regexp.MustCompile(`^\[\s*(\d+)\]\s+(\S+(?: on \S+)?)(\s+\(v6\)(?: on \S+)?)?\s+ALLOW IN\s+(?:Anywhere|Anywhere \(v6\))\s*(?:#\s*(.*))?$`)
)

type FirewallService struct {
	inboundService InboundService
}

func ufwActive() bool {
	if _, err := exec.LookPath("ufw"); err != nil {
		return false
	}
	out, err := ufwCmd("status").CombinedOutput()
	return err == nil && strings.Contains(string(out), "Status: active")
}

// wantedRules returns ufw port specs ("443", "20000:20010/udp") for enabled
// inbounds that listen on a public address.
func (s *FirewallService) wantedRules() (map[string]bool, error) {
	inbounds, err := s.inboundService.GetAllInbounds()
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	mine := map[string]string{} // address of a route's tunnel on this server -> its interface
	for _, t := range tunnels.Specs() {
		mine[t.Addr] = t.Name
	}
	if cs := (&ClusterService{}); cs.Enabled() && cs.Port() > 0 && cs.ListensPublicly() {
		want[strconv.Itoa(cs.Port())+"/tcp"] = true // server network (join and heartbeats)
	}
	if acmeOpen.Load() {
		want[strconv.Itoa(acmePort)+"/tcp"] = true // a certificate is being renewed
	}
	for _, p := range []int{movedPort(), ownDoor.port()} {
		if p > 0 {
			want[strconv.Itoa(p)+"/tcp"] = true // the same around a handover
		}
	}
	if p := (&SettingService{}).publicSubPort(); p > 0 {
		want[strconv.Itoa(p)+"/tcp"] = true // subscriptions
	}
	for _, p := range relays.Ports() {
		want[strconv.Itoa(p)+"/tcp"] = true // routes to exit servers
	}
	tcp, udp := carries.Ports() // the ways tunnels stand by with
	for _, p := range tcp {
		want[strconv.Itoa(p)+"/tcp"] = true
	}
	for _, p := range udp {
		want[strconv.Itoa(p)+"/udp"] = true
	}
	for dev, p := range carries.checksAt() {
		want[strconv.Itoa(p)+" on "+dev] = true
	}
	for dev, p := range doors.ports() {
		want[strconv.Itoa(p)+" on "+dev] = true
	}
	for _, in := range inbounds {
		for _, spec := range fwPorts(in, mine) {
			want[spec] = true
		}
	}
	// GRE from the other end of every link this server keeps
	for _, m := range []*tunnelManager{tunnels, ctlLinks} {
		for _, ip := range m.Remotes() {
			want["gre "+ip] = true
		}
	}
	return want, nil
}

// fwPorts returns the ports an inbound needs open. mine: the address of a
// route's tunnel on this server -> its interface.
func fwPorts(in *model.Inbound, mine map[string]string) (out []string) {
	if !in.Enable || in.Port <= 0 {
		return nil
	}
	var stream struct {
		Network string `json:"network"`
	}
	if json.Unmarshal([]byte(in.StreamSettings), &stream) == nil && stream.Network == "xdrive" {
		return nil // nobody connects to it
	}
	listen := strings.TrimSpace(in.Listen)
	// behind a route: open for its tunnel alone, closed for everyone else
	if dev := mine[listen]; dev != "" {
		return []string{strconv.Itoa(in.Port) + " on " + dev}
	}
	// only inbounds listening on all addresses or a public one get a public
	// rule; one bound to a tunnel or other private address stays private
	if ip := net.ParseIP(listen); ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()) {
		return nil
	}
	if strings.HasPrefix(listen, "/") || strings.HasPrefix(listen, "@") {
		return nil // unix socket
	}
	out = append(out, strconv.Itoa(in.Port)) // tcp and udp
	for _, part := range strings.Split(in.ExtraPorts, ",") {
		part = strings.TrimSpace(part)
		if lo, hi, ok := strings.Cut(part, "-"); ok {
			a, e1 := strconv.Atoi(strings.TrimSpace(lo))
			b, e2 := strconv.Atoi(strings.TrimSpace(hi))
			if e1 == nil && e2 == nil && a > 0 && b >= a && b <= 65535 {
				out = append(out, fmt.Sprintf("%d:%d/udp", a, b), fmt.Sprintf("%d:%d/tcp", a, b))
			}
			continue
		}
		if p, err := strconv.Atoi(part); err == nil && p > 0 && p <= 65535 {
			out = append(out, strconv.Itoa(p))
		}
	}
	return out
}

// blocks returns port if ufw keeps it closed and Shabah may not open it.
func (s *FirewallService) blocks(port int) int {
	if !ufwActive() || (&SettingService{}).FirewallManaged() {
		return 0
	}
	out, err := ufwCmd("status", "numbered").CombinedOutput()
	if err != nil {
		return 0
	}
	spec := strconv.Itoa(port)
	if have, _ := parseUfwRules(string(out), map[string]bool{spec: true, spec + "/tcp": true}); len(have) > 0 {
		return 0
	}
	return port
}

// Sync opens and closes inbound ports. It does nothing unless ufw is active.
func (s *FirewallService) Sync() {
	fwMu.Lock()
	defer fwMu.Unlock()
	if !ufwActive() || !(&SettingService{}).FirewallManaged() {
		return
	}
	want, err := s.wantedRules()
	if err != nil {
		logger.Warning("firewall sync: ", err)
		return
	}
	out, err := ufwCmd("status", "numbered").CombinedOutput()
	if err != nil {
		logger.Warning("firewall sync: ufw status: ", err)
		return
	}
	s.leaveClosed(want)
	have, stale := parseUfwRules(string(out), want)
	// delete from the highest number down so numbering stays valid
	sort.Sort(sort.Reverse(sort.IntSlice(stale)))
	for _, n := range stale {
		if o, err := ufwCmd("--force", "delete", strconv.Itoa(n)).CombinedOutput(); err != nil {
			logger.Warning("firewall: delete rule ", n, ": ", strings.TrimSpace(string(o)))
		}
	}
	for spec := range want {
		if have[spec] {
			continue
		}
		if o, err := ufwCmd(allowArgs(spec)...).CombinedOutput(); err != nil {
			logger.Warning("firewall: allow ", spec, ": ", strings.TrimSpace(string(o)))
		} else {
			logger.Info("firewall: opened ", spec)
		}
	}
}

// leaveClosed takes out of want what was closed when Shabah began to look after
// the ports: whoever closed it may have meant it. An inbound that is gone, or
// has another port now, is forgotten, so its port counts as new the next time.
func (s *FirewallService) leaveClosed(want map[string]bool) {
	set := &SettingService{}
	was := set.firewallClosed()
	left := []string{}
	for _, spec := range was {
		if want[spec] || strings.ContainsAny(spec, "/ ") && !strings.Contains(spec, ":") {
			left = append(left, spec)
		}
		delete(want, spec)
	}
	if len(left) != len(was) {
		_ = set.setFirewallClosed(left)
	}
}

// closedNow lists what Shabah needs and ufw keeps closed.
func (s *FirewallService) closedNow() []string {
	want, err := s.wantedRules()
	if err != nil {
		return nil
	}
	out, err := ufwCmd("status", "verbose").CombinedOutput()
	if err != nil {
		return nil
	}
	closed := []string{}
	for spec := range want {
		if !ufwLets(string(out), spec, "") {
			closed = append(closed, spec)
		}
	}
	sort.Strings(closed)
	return closed
}

// Closed returns the ports of an inbound that ufw does not let in. A port that
// is open for some addresses only is left to whoever arranged that.
func (s *FirewallService) Closed(id int) ([]string, error) {
	in, err := s.inboundService.GetInbound(id)
	if err != nil {
		return nil, err
	}
	closed := []string{}
	fwMu.Lock()
	defer fwMu.Unlock()
	if !ufwActive() {
		return closed, nil
	}
	out, err := ufwCmd("status", "verbose").CombinedOutput()
	if err != nil {
		return closed, nil
	}
	for _, spec := range fwPorts(in, tunnelDevices()) {
		if !ufwLets(string(out), spec, fwProto(in)) {
			closed = append(closed, spec)
		}
	}
	return closed, nil
}

// Open lets an inbound through ufw, and from now on every one that is added.
// Everything else that is closed at this moment stays closed.
func (s *FirewallService) Open(id int) error {
	in, err := s.inboundService.GetInbound(id)
	if err != nil {
		return err
	}
	set := &SettingService{}
	fwMu.Lock()
	closed := set.firewallClosed()
	if !set.FirewallManaged() {
		closed = s.closedNow()
	}
	mine := fwPorts(in, tunnelDevices())
	closed = slices.DeleteFunc(closed, func(spec string) bool { return slices.Contains(mine, spec) })
	if err = set.setFirewallClosed(closed); err == nil {
		err = set.setString("firewallManaged", "true")
	}
	fwMu.Unlock()
	if err != nil {
		return err
	}
	s.Sync()
	return nil
}

func tunnelDevices() map[string]string {
	mine := map[string]string{}
	for _, t := range tunnels.Specs() {
		mine[t.Addr] = t.Name
	}
	return mine
}

// fwProto is what an inbound listens with: "tcp", "udp", or "" for both.
func fwProto(in *model.Inbound) string {
	var stream struct {
		Network string `json:"network"`
	}
	_ = json.Unmarshal([]byte(in.StreamSettings), &stream)
	switch {
	case in.Protocol == model.Hysteria || in.Protocol == model.Wireguard || in.Protocol == model.Masque || stream.Network == "kcp" || stream.Network == "hysteria" || stream.Network == "masque":
		return "udp"
	case in.Protocol == model.VLESS || in.Protocol == model.VMess || in.Protocol == model.Trojan || in.Protocol == model.Http:
		return "tcp"
	}
	return ""
}

var ufwVerboseLine = regexp.MustCompile(`^(\S.*?)\s+(ALLOW|LIMIT)\s+IN\s+(\S.*?)\s*(?:#.*)?$`)

// ufwLets reports whether a rule in "ufw status verbose" lets spec in. A rule
// for one address or network counts too. need narrows a spec without a
// protocol, which is for both, to the one that matters.
func ufwLets(out, spec, need string) bool {
	if ip, ok := strings.CutPrefix(spec, "gre "); ok {
		return regexp.MustCompile(`(?m)\sALLOW IN\s+` + regexp.QuoteMeta(ip) + `(/gre)?(\s|$)`).MatchString(out)
	}
	port, dev, _ := strings.Cut(spec, " on ")
	port, proto, _ := strings.Cut(port, "/")
	if proto == "" {
		proto = need
	}
	lo, hi := portRange(port)
	tcp, udp := false, false
	if strings.Contains(out, "Default: allow (incoming)") {
		return true
	}
	for _, line := range strings.Split(out, "\n") {
		m := ufwVerboseLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil || strings.Contains(m[1], "(v6)") {
			continue
		}
		to, on, _ := strings.Cut(m[1], " on ")
		if on = strings.TrimSpace(on); on != "" && on != dev {
			continue
		}
		to, _, _ = strings.Cut(to, " (") // "80,443/tcp (Nginx Full)"
		if f := strings.Fields(to); len(f) > 1 {
			to = f[1] // "10.0.0.1 443/tcp"
		} else if to == "Anywhere" {
			// a rule for everything from one address is not about this port
			if m[3] == "Anywhere" {
				tcp, udp = true, true
			}
			continue
		}
		ports, pr, _ := strings.Cut(to, "/")
		for _, p := range strings.Split(ports, ",") {
			if a, b := portRange(p); a > 0 && a <= lo && hi <= b {
				tcp, udp = tcp || pr != "udp", udp || pr != "tcp"
			}
		}
	}
	switch proto {
	case "tcp":
		return tcp
	case "udp":
		return udp
	}
	return tcp && udp
}

func portRange(s string) (lo, hi int) {
	a, b, ok := strings.Cut(strings.TrimSpace(s), ":")
	lo, _ = strconv.Atoi(a)
	if hi = lo; ok {
		hi, _ = strconv.Atoi(b)
	}
	return
}

func allowArgs(spec string) []string {
	if ip, ok := strings.CutPrefix(spec, "gre "); ok {
		return []string{"allow", "proto", "gre", "from", ip, "comment", fwComment}
	}
	if port, dev, ok := strings.Cut(spec, " on "); ok {
		return []string{"allow", "in", "on", dev, "to", "any", "port", port, "comment", fwComment}
	}
	return []string{"allow", spec, "comment", fwComment}
}

// SyncAsync runs Sync in the background so API responses are not delayed.
func (s *FirewallService) SyncAsync() {
	go s.Sync()
}

// parseUfwRules finds Shabah's own rules in "ufw status numbered" output.
// It returns the specs still wanted and the rule numbers to delete.
func parseUfwRules(out string, want map[string]bool) (map[string]bool, []int) {
	have := map[string]bool{}
	var stale []int
	for _, line := range strings.Split(out, "\n") {
		if g := fwGreLine.FindStringSubmatch(strings.TrimSpace(line)); g != nil {
			if want["gre "+g[2]] {
				have["gre "+g[2]] = true
			} else if strings.TrimSpace(g[3]) == fwComment {
				n, _ := strconv.Atoi(g[1])
				stale = append(stale, n)
			}
			continue
		}
		m := fwRuleLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		ours := strings.TrimSpace(m[4]) == fwComment
		if _, dev, ok := strings.Cut(m[3], " on "); ok {
			m[2] += " on " + dev // "443 (v6) on shb1"
		}
		if want[m[2]] {
			// a matching rule the admin added counts too; it keeps its own comment.
			// Only the IPv4 rule decides, "ufw allow" adds both families together.
			if m[3] == "" {
				have[m[2]] = true
			}
			continue
		}
		if ours { // only rules Shabah certainly owns are ever deleted
			n, _ := strconv.Atoi(m[1])
			stale = append(stale, n)
		}
	}
	return have, stale
}

// ufwCmd runs ufw with a fixed locale, so its output can be parsed.
func ufwCmd(args ...string) *exec.Cmd {
	c := exec.Command("ufw", args...)
	c.Env = append(os.Environ(), "LC_ALL=C", "LANG=C")
	return c
}

// ufwHasShabahRules reports whether ufw already carries rules added by Shabah.
func ufwHasShabahRules() bool {
	if !ufwActive() {
		return false
	}
	out, err := ufwCmd("status").CombinedOutput()
	return err == nil && strings.Contains(string(out), "shabah")
}

// pickFreeLocalPort returns a random loopback TCP port in [base, base+span)
// that nothing listens on right now.
func pickFreeLocalPort(base, span int) int {
	for i := 0; i < 50; i++ {
		p := base + mrand.Intn(span)
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
		if err == nil {
			l.Close()
			return p
		}
	}
	return base + mrand.Intn(span)
}
