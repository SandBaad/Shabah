package sub

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/goccy/go-json"
)

func TestClashProfile(t *testing.T) {
	vmess := "vmess://" + base64.StdEncoding.EncodeToString([]byte(`{"v":"2","ps":"vm","add":"a.example.com","port":443,"id":"11111111-2222-4333-8444-555555555555","net":"ws","path":"/w","host":"h.example.com","tls":"tls","sni":"s.example.com"}`))
	const id = "11111111-2222-4333-8444-555555555555"
	key := "xhGUGB5oFjMJ2SVZmYXWHbQWhEJxFdUqVvEl1LnoT1s"
	links := []string{
		"vless://" + id + "@a.example.com:443?type=tcp&security=reality&pbk=" + key + "&sid=ab12&sni=www.example.com&fp=chrome&flow=xtls-rprx-vision#one\nvless://" + id + "@b.example.com:8443?type=xhttp&path=%2Fx&mode=auto&security=reality&pbk=" + key + "&sid=&sni=www.example.com#one",
		"vless://" + id + "@a.example.com:80?type=ws&path=%2Fws&security=none#ws",
		"vless://" + id + "@a.example.com:80?type=grpc&serviceName=g&security=tls&sni=x.example.com#grpc",
		"vless://" + id + "@a.example.com:80?type=kcp#no equivalent",
		"trojan://pa%40ss@a.example.com:443?type=tcp&security=tls&sni=x.example.com#tr",
		"ss://" + base64.RawURLEncoding.EncodeToString([]byte("aes-256-gcm:secret")) + "@a.example.com:8388?type=tcp#ss",
		"hysteria2://pw@a.example.com:443?sni=x.example.com&insecure=1&alpn=h3#hy",
		vmess, "not a link",
	}
	text, n := clashProfile(links, "My VPN")
	if n != 8 {
		t.Fatalf("%d servers", n)
	}
	var v struct {
		Proxies []map[string]any `json:"proxies"`
	}
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatal(err)
	}
	names := map[string]map[string]any{}
	for _, p := range v.Proxies {
		names[p["name"].(string)] = p
	}
	if len(names) != 8 {
		t.Errorf("names must differ: %v", names)
	}
	if names["tr"]["password"] != "pa@ss" || names["one"]["flow"] != "xtls-rprx-vision" || names["one 2"]["network"] != "xhttp" || names["vm"]["servername"] != "s.example.com" {
		t.Errorf("wrong values: %s", text)
	}
	// the real core has the last word, where it is at hand
	core := os.Getenv("MIHOMO")
	if core == "" {
		return
	}
	d := t.TempDir()
	f := filepath.Join(d, "c.yaml")
	_ = os.WriteFile(f, []byte(text), 0o600)
	if out, err := exec.Command(core, "-t", "-d", d, "-f", f).CombinedOutput(); err != nil {
		t.Errorf("mihomo: %v\n%s", err, out)
	}
}

func TestPageOnlyForBrowsers(t *testing.T) {
	for v, want := range map[string]string{"plain title": "plain title", "عنوان": "base64:2LnZhtmI2KfZhg=="} {
		if got := headerText(v); got != want {
			t.Errorf("%q became %q", v, got)
		}
	}
	for v, want := range map[string]string{"@me": "https://t.me/me", "javascript:alert(1)": "", " https://x.example.com ": "https://x.example.com", "": ""} {
		if got := safeLink(v); got != want {
			t.Errorf("support %q became %q", v, got)
		}
	}
}
