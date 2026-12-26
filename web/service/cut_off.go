package service

import (
	"strconv"
	"strings"

	"github.com/alireza0/x-ui/database/model"
)

// Taking a user out of the core only refuses new connections: one that is
// already open, such as a long download, goes on until it ends. These close
// what is open.

// parsePorts reads "443,2000-2010".
func parsePorts(spec string) map[uint16]bool {
	out := map[uint16]bool{}
	for _, part := range strings.Split(spec, ",") {
		from, to, ranged := strings.Cut(strings.TrimSpace(part), "-")
		a, err := strconv.ParseUint(from, 10, 16)
		if err != nil {
			continue
		}
		b := a
		if ranged {
			if b, err = strconv.ParseUint(to, 10, 16); err != nil {
				continue
			}
		}
		for ; a <= b; a++ {
			out[uint16(a)] = true
		}
	}
	return out
}

// cutOff closes the connections from the given addresses to an inbound. It
// reports false when some may still be open: behind a CDN or a proxy the
// address is not the one of the connection, and UDP has none to close. Others
// behind the same address reconnect by themselves.
func cutOff(ips []string, ports string) bool {
	if len(ips) == 0 {
		return true
	}
	want := map[string]bool{}
	for _, ip := range ips {
		want[strings.Trim(ip, "[]")] = false
	}
	found := withStandIns(want)
	if err := closeConnections(found, parsePorts(ports)); err != nil {
		return false
	}
	for ip := range want {
		if !found[ip] && !found[standInFor(ip)] {
			return false
		}
	}
	return true
}

func portsOf(in *model.Inbound) string { return strconv.Itoa(in.Port) + "," + in.ExtraPorts }

// sameSecrets reports whether a config still opens the same door.
func sameSecrets(a, b *model.Client) bool {
	return a.ID == b.ID && a.Password == b.Password && a.Auth == b.Auth && a.Pass == b.Pass &&
		a.PublicKey == b.PublicKey && a.PreSharedKey == b.PreSharedKey
}
