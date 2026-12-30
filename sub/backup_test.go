package sub

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/web/service"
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

// The config names the server's own address while the subscription was asked by
// its domain, and the row for the backup may have been typed in by hand.
func TestBackupLinksByAddress(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	if err := database.InitDB(filepath.Join(t.TempDir(), "x.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	db.Create(&model.Setting{Key: "tunnelEndpoint", Value: "198.51.100.8"})
	db.Create(&model.Node{Name: "spare", Role: "exit", Status: "active", PublicIP: "198.51.100.20", Mirror: "sleep"})
	row := func(dest, more string) string {
		return `{"forceTls":"same","dest":"` + dest + `","port":443,"remark":""` + more + `}`
	}
	links := func(rows ...string) []string {
		in := &model.Inbound{Protocol: model.VLESS, Port: 443, Remark: "home", Settings: `{"clients":[{"id":"u","email":"a","enable":true}],"decryption":"none"}`,
			StreamSettings: `{"network":"tcp","security":"tls","tlsSettings":{},"tcpSettings":{},"externalProxy":[` + strings.Join(rows, ",") + `]}`}
		s := &SubService{address: "panel.example.com", remarkModel: "-i"} // names show the inbound alone
		withBackup(in, s.address)
		return strings.Split(s.getLink(in, "a"), "\n")
	}
	l := links(row("198.51.100.8", ""))
	if len(l) != 2 || !strings.HasSuffix(l[0], "#home") || !strings.Contains(l[1], "@198.51.100.20:443") || !strings.HasSuffix(l[1], "#home-spare") {
		t.Fatal("no twin for the server's own address:", l)
	}
	l = links(row("198.51.100.8", `,"sni":"front.example.net"`))
	if len(l) != 2 || !strings.Contains(l[0], "sni=front.example.net") || !strings.Contains(l[1], "sni=front.example.net") {
		t.Error("the name that was set by hand:", l)
	}
	l = links(row("198.51.100.8", ""), row("198.51.100.20", ""))
	if len(l) != 2 || !strings.HasSuffix(l[1], "#home-spare") {
		t.Error("a second row for the backup:", l)
	}
	if l = links(row("203.0.113.7", "")); len(l) != 1 {
		t.Error("through a server in between:", l)
	}
}

func TestLinksWhileTheBackupServes(t *testing.T) {
	hosts := service.MirrorHosts{Main: "198.51.100.8", Backup: "198.51.100.20", BackupName: "spare", Moved: true, Name: "sub.example.com"}
	links := func(host, rows string) []string {
		stream := `{"network":"tcp","security":"tls","tlsSettings":{},"tcpSettings":{}`
		if rows != "" {
			stream += `,"externalProxy":[` + rows + `]`
		}
		in := &model.Inbound{Protocol: model.VLESS, Port: 443, Remark: "home", StreamSettings: stream + "}",
			Settings: `{"clients":[{"id":"u","email":"a","enable":true}],"decryption":"none"}`}
		s := &SubService{address: host, remarkModel: "-io"}
		rowsForBackup(in, host, hosts, false)
		return strings.Split(s.getLink(in, "a"), "\n")
	}
	row := func(dest, remark string) string {
		return `{"forceTls":"same","dest":"` + dest + `","port":443,"remark":"` + remark + `"}`
	}
	is := func(what string, l []string, want ...string) {
		t.Helper()
		if len(l) != len(want) {
			t.Fatal(what, len(l), "links", l)
		}
		for i, w := range want {
			for part := range strings.FieldsSeq(w) {
				if !strings.Contains(l[i], part) {
					t.Errorf("%s: no %s in %s", what, part, l[i])
				}
			}
		}
	}
	is("asked by address", links("198.51.100.8", ""), "@198.51.100.20:443")
	is("asked by the name that moves", links("sub.example.com", ""), "@sub.example.com:443")
	is("asked by another name", links("panel.example.com", ""), "@198.51.100.20:443 sni=panel.example.com")
	is("written by hand", links("sub.example.com", row("198.51.100.8", "de")), "@198.51.100.20:443 sni=sub.example.com -de")
	is("both written by hand", links("sub.example.com", row("198.51.100.8", "de")+","+row("198.51.100.20", "spare")), "@198.51.100.20:443 -de")
	is("through Iran as well", links("sub.example.com", row("203.0.113.7", "ir")+","+row("198.51.100.8", "de")), "@203.0.113.7:443 -ir", "@198.51.100.20:443 -de")
	is("the name and the address", links("sub.example.com", row("sub.example.com", "n")+","+row("198.51.100.8", "de")), "@sub.example.com:443 -n", "@198.51.100.20:443 -de")
}
