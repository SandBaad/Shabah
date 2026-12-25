package sub

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

func TestBackupLinks(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	if err := database.InitDB(filepath.Join(t.TempDir(), "x.db")); err != nil {
		t.Fatal(err)
	}
	links := func(stream, listen string) []string {
		in := &model.Inbound{Protocol: model.VLESS, Port: 443, Listen: listen, StreamSettings: stream, Settings: `{"clients":[{"id":"u","email":"a","enable":true}],"decryption":"none"}`}
		s := &SubService{address: "panel.example.com", remarkModel: "-ieo"}
		withBackup(in, s.address)
		return strings.Split(s.getLink(in, "a"), "\n")
	}
	plain := `{"network":"tcp","security":"none","tcpSettings":{}}`
	if l := links(plain, ""); len(l) != 1 {
		t.Fatal("two links without a backup", l)
	}
	database.GetDB().Create(&model.Node{Name: "spare", Role: "exit", Status: "active", PublicIP: "198.51.100.20", Mirror: "live"})
	l := links(plain, "")
	if len(l) != 2 || !strings.Contains(l[0], "@panel.example.com:443") || !strings.Contains(l[1], "@198.51.100.20:443") || !strings.Contains(l[1], "spare") {
		t.Fatal(l)
	}
	// TLS has to ask for the same name at the other address
	l = links(`{"network":"tcp","security":"tls","tlsSettings":{},"tcpSettings":{}}`, "")
	if len(l) != 2 || !strings.Contains(l[1], "sni=panel.example.com") {
		t.Error(l)
	}
	// through a server in between, or only reached over a tunnel: no twin
	if l = links(`{"network":"tcp","security":"none","tcpSettings":{},"externalProxy":[{"forceTls":"same","dest":"203.0.113.7","port":443,"remark":"e"}]}`, "10.213.0.2"); len(l) != 1 {
		t.Error(l)
	}
	if l = links(plain, "10.213.0.2"); len(l) != 1 {
		t.Error(l)
	}
}
