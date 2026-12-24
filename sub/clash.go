package sub

import (
	"encoding/base64"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/goccy/go-json"
)

// Mihomo (Clash Meta) reads JSON as well as YAML, so the profile is written as
// JSON and needs no escaping rules of its own.

var clashApp = regexp.MustCompile(`(?i)^(clash|mihomo|stash|flclash|clashmeta|clash-verge|sparkle)`)

type kv = map[string]any

// clashProfile turns share links into a Mihomo profile. Links Mihomo has no
// equivalent for are left out.
func clashProfile(links []string, title string) (string, int) {
	var proxies []kv
	names := []string{}
	used := map[string]int{}
	for _, all := range links {
		for _, l := range strings.Split(all, "\n") {
			p := clashProxy(strings.TrimSpace(l))
			if p == nil {
				continue
			}
			name := linkName(l)
			if used[name]++; used[name] > 1 {
				name += " " + strconv.Itoa(used[name])
			}
			p["name"] = name
			names = append(names, name)
			proxies = append(proxies, p)
		}
	}
	if len(proxies) == 0 {
		return "", 0
	}
	auto := "Auto"
	for used[auto] > 0 || auto == title {
		auto += " "
	}
	out := kv{
		"mixed-port": 7890, "allow-lan": false, "mode": "rule", "log-level": "warning", "ipv6": true,
		"dns":     kv{"enable": true, "enhanced-mode": "fake-ip", "nameserver": []string{"https://1.1.1.1/dns-query", "https://8.8.8.8/dns-query"}, "proxy-server-nameserver": []string{"1.1.1.1", "8.8.8.8"}},
		"proxies": proxies,
		"proxy-groups": []kv{
			{"name": "PROXY", "type": "select", "proxies": append([]string{auto}, names...)},
			{"name": auto, "type": "url-test", "url": "https://www.gstatic.com/generate_204", "interval": 300, "proxies": names},
		},
		"rules": []string{"IP-CIDR,127.0.0.0/8,DIRECT,no-resolve", "IP-CIDR,10.0.0.0/8,DIRECT,no-resolve", "IP-CIDR,172.16.0.0/12,DIRECT,no-resolve", "IP-CIDR,192.168.0.0/16,DIRECT,no-resolve", "DOMAIN-SUFFIX,ir,DIRECT", "MATCH,PROXY"},
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	return string(b), len(proxies)
}

func clashProxy(link string) kv {
	if rest, ok := strings.CutPrefix(link, "vmess://"); ok {
		return clashVmess(rest)
	}
	u, err := url.Parse(link)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return nil
	}
	q := u.Query()
	p := kv{"server": u.Hostname(), "port": port, "udp": true}
	switch u.Scheme {
	case "vless":
		p["type"], p["uuid"] = "vless", u.User.Username()
		if f := q.Get("flow"); f != "" {
			p["flow"] = f
		}
		if e := q.Get("encryption"); e != "" && e != "none" {
			p["encryption"] = e
		}
	case "trojan":
		p["type"], p["password"] = "trojan", u.User.Username()
	case "ss":
		user := u.User.Username()
		if pass, ok := u.User.Password(); ok {
			user += ":" + pass
		} else if b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(user, "=")); err == nil {
			user = string(b)
		} else if b, err := base64.StdEncoding.DecodeString(user); err == nil {
			user = string(b)
		}
		method, pass, ok := strings.Cut(user, ":")
		if !ok || q.Get("type") != "" && q.Get("type") != "tcp" || q.Get("security") == "tls" || q.Get("headerType") == "http" {
			return nil
		}
		p["type"], p["cipher"], p["password"] = "ss", method, pass
		return p
	case "hysteria2":
		p["type"], p["password"] = "hysteria2", u.User.Username()
		if v := q.Get("sni"); v != "" {
			p["sni"] = v
		}
		if q.Get("insecure") == "1" {
			p["skip-cert-verify"] = true
		}
		if v := q.Get("alpn"); v != "" {
			p["alpn"] = strings.Split(v, ",")
		}
		if v := q.Get("obfs"); v != "" {
			p["obfs"], p["obfs-password"] = v, q.Get("obfs-password")
		}
		if v := q.Get("mport"); v != "" {
			p["ports"] = v
		}
		if v := q.Get("pinSHA256"); v != "" {
			p["fingerprint"] = strings.ReplaceAll(v, ":", "")
		}
		return p
	default:
		return nil
	}
	get := q.Get
	if !clashTransport(p, get("type"), get("headerType"), get("host"), first(get("path"), get("serviceName")), get("mode"), get("extra")) {
		return nil
	}
	return clashSecurity(p, get)
}

func clashVmess(b64 string) kv {
	b, err := base64.StdEncoding.DecodeString(b64)
	v := map[string]any{}
	if err != nil || json.Unmarshal(b, &v) != nil {
		return nil
	}
	get := func(k string) string {
		switch x := v[k].(type) {
		case string:
			return x
		case float64:
			return strconv.Itoa(int(x))
		case bool:
			if x {
				return "1"
			}
		}
		return ""
	}
	port, _ := strconv.Atoi(get("port"))
	if port == 0 || get("add") == "" {
		return nil
	}
	p := kv{"type": "vmess", "server": get("add"), "port": port, "uuid": get("id"), "alterId": 0, "cipher": "auto", "udp": true}
	if !clashTransport(p, get("net"), get("type"), get("host"), get("path"), get("mode"), "") {
		return nil
	}
	return clashSecurity(p, func(k string) string {
		if k == "security" {
			k = "tls"
		}
		return get(k)
	})
}

func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func clashTransport(p kv, network, header, host, path, mode, extra string) bool {
	hosts := kv{}
	if host != "" {
		hosts["Host"] = host
	}
	switch network {
	case "", "tcp", "raw":
		if header == "http" {
			o := kv{"path": []string{first(path, "/")}}
			if host != "" {
				o["headers"] = kv{"Host": []string{host}}
			}
			p["network"], p["http-opts"] = "http", o
		} else {
			p["network"] = "tcp"
		}
	case "ws":
		p["network"], p["ws-opts"] = "ws", kv{"path": first(path, "/"), "headers": hosts}
	case "httpupgrade":
		p["network"], p["ws-opts"] = "ws", kv{"path": first(path, "/"), "headers": hosts, "v2ray-http-upgrade": true}
	case "grpc":
		p["network"], p["grpc-opts"] = "grpc", kv{"grpc-service-name": path}
	case "xhttp", "splithttp":
		if p["type"] != "vless" {
			return false
		}
		o := kv{"path": first(path, "/"), "mode": first(mode, "auto")}
		if host != "" {
			o["host"] = host
		}
		// settings the server insists on and Mihomo cannot be told in the same words
		x := map[string]any{}
		if extra != "" && json.Unmarshal([]byte(extra), &x) != nil {
			return false
		}
		for k, val := range x {
			switch k {
			case "noGRPCHeader":
				o["no-grpc-header"] = val
			case "xPaddingBytes":
				o["x-padding-bytes"] = val
			case "xmux", "scMaxEachPostBytes", "scMinPostsIntervalMs", "headers":
			default:
				return false
			}
		}
		p["network"], p["xhttp-opts"] = "xhttp", o
	default:
		return false
	}
	return true
}

func clashSecurity(p kv, get func(string) string) kv {
	sni := "servername"
	if p["type"] == "trojan" {
		sni = "sni"
	}
	switch get("security") {
	case "tls":
		p["tls"] = true
	case "reality":
		p["tls"] = true
		p["reality-opts"] = kv{"public-key": get("pbk"), "short-id": get("sid")}
	default:
		if p["type"] == "trojan" {
			return nil // Mihomo speaks Trojan only inside TLS
		}
		return p
	}
	if v := get("sni"); v != "" {
		p[sni] = v
	}
	p["client-fingerprint"] = first(get("fp"), "chrome")
	if v := get("alpn"); v != "" {
		p["alpn"] = strings.Split(v, ",")
	}
	if v := get("allowInsecure"); v == "1" || v == "true" {
		p["skip-cert-verify"] = true
	}
	return p
}
