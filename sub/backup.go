package sub

import (
	"encoding/json"
	"net"
	"slices"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/web/service"
)

// withBackup gives every config that leads straight to the main server a twin
// that leads to its backup: same keys, other address. A config that goes
// through a server in between needs none, that server changes over by itself.
// host is the address links have otherwise.
func withBackup(in *model.Inbound, host string) {
	hosts, mainLost, ok := service.ShareHosts()
	if !ok {
		return
	}
	stream := map[string]any{}
	if in.StreamSettings != "" && json.Unmarshal([]byte(in.StreamSettings), &stream) != nil {
		return
	}
	main := host
	if hosts.Main != "" {
		main = hosts.Main // the backup answers: links must not lead to the asked address twice
	}
	eps, _ := stream["externalProxy"].([]any)
	if len(eps) == 0 {
		if ip := net.ParseIP(in.Listen); ip != nil && ip.IsPrivate() {
			return // only reached over a tunnel
		}
		eps = []any{map[string]any{"forceTls": "same", "dest": main, "port": float64(in.Port), "remark": ""}}
	}
	out := []any{}
	for _, x := range eps {
		ep, _ := x.(map[string]any)
		dest, _ := ep["dest"].(string)
		// the backup may have been asked through a server in between, whose
		// address then stands in links that lead there on purpose
		if dest != main && (dest != host || net.ParseIP(host) != nil) {
			out = append(out, x)
			continue
		}
		twin := map[string]any{}
		for k, v := range ep {
			twin[k] = v
		}
		twin["dest"], twin["remark"] = hosts.Backup, hosts.BackupName
		if name := serverName(stream, dest, host); name != "" {
			ep["sni"], twin["sni"] = name, name
		}
		if mainLost {
			out = append(out, twin, ep)
		} else {
			out = append(out, ep, twin)
		}
	}
	stream["externalProxy"] = out
	if b, err := json.Marshal(stream); err == nil {
		in.StreamSettings = string(b)
	}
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
