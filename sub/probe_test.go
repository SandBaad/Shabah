package sub

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

func TestBackupProbe(t *testing.T) {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	if err := database.InitDB(filepath.Join(t.TempDir(), "x.db")); err != nil {
		t.Fatal(err)
	}
	db := database.GetDB()
	db.Create(&model.Setting{Key: "tunnelEndpoint", Value: "198.51.100.8"})
	db.Create(&model.Node{Name: "spare", Role: "exit", Status: "active", PublicIP: "198.51.100.20", Mirror: "sleep"})
	in := &model.Inbound{Protocol: model.VLESS, Port: 443, Settings: `{"clients":[{"id":"8a1f2f6e-6a53-4f0e-9d3e-2b1c0a9d8e7f","email":"a","enable":true}],"decryption":"none"}`,
		StreamSettings: `{"network":"tcp","security":"none","tcpSettings":{"header":{"type":"none"}}}`}
	b, err := backupProbe(in, model.Client{ID: "8a1f2f6e-6a53-4f0e-9d3e-2b1c0a9d8e7f", Email: "a", Enable: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Log(string(b))
	var o struct {
		Tag      string `json:"tag"`
		Protocol string `json:"protocol"`
		Settings struct {
			Address string `json:"address"`
			Vnext   []struct {
				Address string `json:"address"`
			} `json:"vnext"`
		} `json:"settings"`
	}
	if json.Unmarshal(b, &o) != nil || o.Tag != "proxy" || o.Protocol != "vless" || o.Settings.Address != "198.51.100.20" && (len(o.Settings.Vnext) == 0 || o.Settings.Vnext[0].Address != "198.51.100.20") {
		t.Error("not a config that leads to the backup:", string(b))
	}
	in.StreamSettings = `{"network":"tcp","externalProxy":[{"forceTls":"same","dest":"203.0.113.7","port":443,"remark":"e"}]}`
	if b, err := backupProbe(in, model.Client{Email: "a"}); err == nil {
		t.Error("a config that leads elsewhere:", string(b))
	}
}
