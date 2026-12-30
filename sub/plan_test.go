package sub

import (
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

// Two servers compare what they would hand out. What is drawn by lot in a link
// must not differ there, and everything else must.
func TestPlansOfReality(t *testing.T) {
	for _, proto := range []model.Protocol{model.VLESS, model.Trojan} {
		t.Run(string(proto), func(t *testing.T) {
			if err := database.InitDB(filepath.Join(t.TempDir(), "x.db")); err != nil {
				t.Fatal(err)
			}
			in := model.Inbound{Tag: "one", Enable: true, Protocol: proto, Port: 443, Settings: `{"clients":[],"decryption":"none"}`}
			if err := database.GetDB().Create(&in).Error; err != nil {
				t.Fatal(err)
			}
			plan := func(host, names, ids, key, network string, port int) string {
				t.Helper()
				err := database.GetDB().Model(&model.Inbound{}).Where("id = ?", in.Id).Updates(map[string]any{"port": port, "stream_settings": fmt.Sprintf(`{"network":"%s","security":"reality","realitySettings":{"serverNames":[%s],"shortIds":[%s],"settings":{"publicKey":"%s","fingerprint":"chrome"}}}`, network, names, ids, key)}).Error
				if err != nil {
					t.Fatal(err)
				}
				return strings.Join(plannedLinks(host), "\n")
			}
			const names, ids = `"a.example.org","b.example.org","c.example.org"`, `"01","02","0304"`
			want := plan("sub.example.com", names, ids, "KEY", "tcp", 443)
			for range 20 {
				if got := plan("sub.example.com", `"c.example.org","a.example.org","b.example.org"`, `"0304","02","01"`, "KEY", "tcp", 443); got != want {
					t.Fatalf("differs:\n%s\n%s", got, want)
				}
			}
			for what, got := range map[string]string{
				"host":      plan("other.example.com", names, ids, "KEY", "tcp", 443),
				"name":      plan("sub.example.com", `"a.example.org","b.example.org"`, ids, "KEY", "tcp", 443),
				"short id":  plan("sub.example.com", names, `"01","02","0305"`, "KEY", "tcp", 443),
				"key":       plan("sub.example.com", names, ids, "KEY2", "tcp", 443),
				"transport": plan("sub.example.com", names, ids, "KEY", "grpc", 443),
				"port":      plan("sub.example.com", names, ids, "KEY", "tcp", 8443),
			} {
				if got == want {
					t.Error("another", what, "was not noticed")
				}
			}

			// people still get a drawn one of each
			plan("sub.example.com", names, ids, "KEY", "tcp", 443)
			var row model.Inbound
			database.GetDB().First(&row, in.Id)
			row.Settings = `{"clients":[{"id":"u","password":"p","email":"e"}],"decryption":"none"}`
			s := NewSubService(false, "-ieo")
			s.address = "sub.example.com"
			seen := map[string]map[string]bool{"sni": {}, "sid": {}, "spx": {}}
			for range 60 {
				u, err := url.Parse(s.getLink(&row, "e"))
				if err != nil {
					t.Fatal(err)
				}
				for k := range seen {
					seen[k][u.Query().Get(k)] = true
				}
			}
			if len(seen["sni"]) != 3 || len(seen["sid"]) != 3 || len(seen["spx"]) != 60 {
				t.Error("not drawn any more:", len(seen["sni"]), len(seen["sid"]), len(seen["spx"]))
			}
		})
	}
}
