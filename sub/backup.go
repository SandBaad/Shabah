package sub

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"slices"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/web/service"
)

// withBackup gives every config that leads straight to the main server a twin
// that leads to its backup: same keys, other address. A config that goes
// through a server in between needs none, that server changes over by itself,
// and one that has a row for the backup already gets no second one.
// host is the address links have otherwise. Rows for the backup are marked, so that
// their name says so in every app.
func withBackup(in *model.Inbound, host string) {
	if hosts, mainLost, ok := service.ShareHosts(); ok {
		rowsForBackup(in, host, hosts, mainLost)
	}
}

func rowsForBackup(in *model.Inbound, host string, hosts service.MirrorHosts, mainLost bool) {
	stream := map[string]any{}
	if in.StreamSettings != "" && json.Unmarshal([]byte(in.StreamSettings), &stream) != nil {
		return
	}
	main := host
	if service.MirrorOn() && (net.ParseIP(host) != nil || host == hosts.Backup) {
		// the backup answers and was asked by its own address. Asked by name it
		// says what the main server says to the same question.
		main = hosts.Main
	}
	eps, _ := stream["externalProxy"].([]any)
	if len(eps) == 0 {
		if ip := net.ParseIP(in.Listen); ip != nil && ip.IsPrivate() {
			return // only reached over a tunnel
		}
		eps = []any{map[string]any{"forceTls": "same", "dest": main, "port": float64(in.Port), "remark": ""}}
	}
	// the main server has its own address and the one that was asked. The
	// backup may have been asked through a server in between, whose address
	// then stands in links that lead there on purpose
	leadsToMain := toMain(main, host, hosts)
	if hosts.Hidden && !hosts.Moved {
		return
	}
	if hosts.Moved {
		stream["externalProxy"] = movedRows(eps, stream, host, hosts, leadsToMain)
		if b, err := json.Marshal(stream); err == nil {
			in.StreamSettings = string(b)
		}
		return
	}
	there := map[any]bool{} // ports with a row for the backup
	for _, x := range eps {
		if ep, _ := x.(map[string]any); ep["dest"] == hosts.Backup {
			there[ep["port"]], ep["backup"] = true, true
			if name, _ := ep["remark"].(string); name == "" {
				ep["remark"] = hosts.BackupName
			}
		}
	}
	made := map[string]bool{}
	out := []any{}
	for _, x := range eps {
		out = append(out, x)
		ep, _ := x.(map[string]any)
		dest, _ := ep["dest"].(string)
		if !leadsToMain(dest) || there[ep["port"]] {
			continue
		}
		if sni, _ := ep["sni"].(string); sni == "" { // one that was set by hand stays
			if name := serverName(stream, dest, host); name != "" {
				ep["sni"] = name
			}
		}
		twin := maps.Clone(ep)
		twin["dest"], twin["remark"], twin["backup"] = hosts.Backup, hosts.BackupName, true
		// the server's address and its name in two rows need the backup once
		if b, _ := json.Marshal(twin); !made[string(b)] {
			made[string(b)] = true
			out = append(out, twin)
		}
	}
	if mainLost { // the one that works comes first
		slices.SortStableFunc(out, func(a, b any) int { return rank(a, hosts.Backup) - rank(b, hosts.Backup) })
	}
	stream["externalProxy"] = out
	if b, err := json.Marshal(stream); err == nil {
		in.StreamSettings = string(b)
	}
}

func toMain(main, host string, hosts service.MirrorHosts) func(string) bool {
	return func(dest string) bool {
		return dest != "" && dest != hosts.Backup && (dest == main || dest == hosts.Main || dest == host && net.ParseIP(host) == nil)
	}
}

// movedForGood writes the rows down as they are shown while the backup serves:
// it is the main server from now on, and apps must not notice.
func movedForGood(in *model.Inbound, hosts service.MirrorHosts) {
	stream := map[string]any{}
	if json.Unmarshal([]byte(in.StreamSettings), &stream) != nil {
		return
	}
	eps, _ := stream["externalProxy"].([]any)
	if len(eps) == 0 {
		return // the address is whatever is asked for
	}
	stream["externalProxy"] = movedRows(eps, stream, hosts.Name, hosts, toMain(hosts.Main, hosts.Name, hosts))
	if b, err := json.MarshalIndent(stream, "", "  "); err == nil {
		in.StreamSettings = string(b)
	}
}

// movedRows leads everything direct to the backup while it serves. Each row
// keeps its name, by which apps know the config somebody chose. The name that
// moves by itself stays as it is written.
func movedRows(eps []any, stream map[string]any, host string, hosts service.MirrorHosts, leadsToMain func(string) bool) []any {
	out, made := []any{}, map[int]bool{}
	moved := map[any]bool{} // ports of those that lead to the backup now
	for i, x := range eps {
		ep, _ := x.(map[string]any)
		dest, _ := ep["dest"].(string)
		if !leadsToMain(dest) || dest == hosts.Name {
			continue
		}
		if sni, _ := ep["sni"].(string); sni == "" {
			if name := serverName(stream, dest, host); name != "" {
				ep["sni"] = name
			}
		}
		ep["dest"] = hosts.Backup
		moved[ep["port"]], made[i] = true, true
	}
	same := map[string]bool{} // the server's address and its name became one
	for i, x := range eps {
		ep, _ := x.(map[string]any)
		if made[i] {
			key := fmt.Sprint(ep["port"], " ", ep["sni"], " ", ep["forceTls"])
			if same[key] {
				continue
			}
			same[key] = true
		} else if ep["dest"] == hosts.Backup && moved[ep["port"]] {
			continue // the row for the backup, beside the one that took its place
		}
		out = append(out, ep)
	}
	return out
}

func rank(x any, backup string) int {
	if ep, _ := x.(map[string]any); ep["dest"] == backup {
		return 0
	}
	return 1
}

// serverName is the name TLS has to ask for when the address no longer says it.
func serverName(stream map[string]any, dest, host string) string {
	if stream["security"] != "tls" {
		return ""
	}
	tls, _ := stream["tlsSettings"].(map[string]any)
	if name, _ := tls["serverName"].(string); name != "" {
		return ""
	}
	names := []string{dest, host}
	i := slices.IndexFunc(names, func(n string) bool { return n != "" && net.ParseIP(n) == nil })
	if i < 0 {
		return ""
	}
	return names[i]
}
