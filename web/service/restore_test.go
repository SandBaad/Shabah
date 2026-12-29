package service

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/util/tgchat"
	"github.com/alireza0/x-ui/web/locale"
	"github.com/alireza0/x-ui/web/session"
	"github.com/alireza0/x-ui/xray"

	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
)

// core puts a stand-in for Xray in place that runs what the script says.
func core(t *testing.T, script string) {
	t.Helper()
	must(t, os.WriteFile(xray.GetBinaryPath(), []byte("#!/bin/bash\n[ \"$1\" = -version ] && { echo \"Xray 1.0.0 (test)\"; exit 0; }\n"+script+"\n"), 0o755))
}

func marker(t *testing.T) (v string) {
	t.Helper()
	must(t, database.GetDB().Model(&model.Setting{}).Where("key = 'marker'").Pluck("value", &v).Error)
	return v
}

func mark(t *testing.T, v string) {
	t.Helper()
	must(t, database.GetDB().Where("key = 'marker'").Delete(&model.Setting{}).Error)
	must(t, database.GetDB().Create(&model.Setting{Key: "marker", Value: v}).Error)
}

func restore(t *testing.T, b []byte, anyway bool) (error, error) {
	t.Helper()
	name := filepath.Join(t.TempDir(), "up.db")
	must(t, os.WriteFile(name, b, 0o600))
	f, err := os.Open(name)
	must(t, err)
	defer f.Close()
	return (&ServerService{}).RestoreDB(f, anyway)
}

func ownPanel(t *testing.T) {
	t.Helper()
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	t.Setenv("XUI_BIN_FOLDER", t.TempDir())
	must(t, database.InitDB(config.GetDBPath()))
	t.Cleanup(func() { _ = database.CloseDB() })
}

func TestRestoreIsTriedOut(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	ownPanel(t)
	was := coreSettleTime
	coreSettleTime = 700 * time.Millisecond
	s := &ServerService{}
	t.Cleanup(func() { coreSettleTime = was; _ = s.xrayService.StopXray() })
	// a core that takes one configuration and refuses the other
	core(t, `grep -q "refused-tag" "$2" && { echo "Failed to start: no such certificate"; exit 23; }; exec sleep 60`)
	kept := config.GetDBPath() + ".before-restore"
	clean := func() {
		t.Helper()
		left, _ := filepath.Glob(filepath.Join(config.GetDBFolderPath(), "restore-*"))
		if _, err := os.Stat(kept); err == nil || len(left) > 0 || database.Restoring() {
			t.Error("left behind:", err, left, database.Restoring())
		}
	}

	mark(t, "good backup")
	good, err := s.GetDb()
	must(t, err)
	set := &SettingService{}
	tpl, err := set.GetXrayConfigTemplate()
	must(t, err)
	mark(t, "refused backup")
	must(t, set.saveSetting("xrayTemplateConfig", strings.Replace(tpl, `"loglevel": "warning"`, `"loglevel": "refused-tag"`, 1)))
	bad, err := s.GetDb()
	must(t, err)
	must(t, set.saveSetting("xrayTemplateConfig", tpl))
	mark(t, "today")
	must(t, database.GetDB().Create(&model.AdminSession{Hash: "h", UserId: 1, ExpiresAt: time.Now().Add(time.Hour).Unix()}).Error)
	must(t, s.xrayService.RestartXray(true))
	sessions := func() (n int64) {
		must(t, database.GetDB().Model(&model.AdminSession{}).Count(&n).Error)
		return n
	}

	before := p
	if _, err := restore(t, []byte("a note"), false); err == nil || p != before || !p.IsRunning() {
		t.Error("a file that is no database must not touch the core:", err)
	}
	_, err = restore(t, bad, false)
	var refuses *CoreRefuses
	if !errors.As(err, &refuses) || !strings.Contains(err.Error(), "no such certificate") {
		t.Error("the reason:", err)
	}
	if marker(t) != "today" || !s.xrayService.IsXrayRunning() || sessions() != 1 {
		t.Error("not as before:", marker(t), s.xrayService.IsXrayRunning(), sessions())
	}
	clean()

	if core, err := restore(t, bad, true); err != nil || core == nil {
		t.Error("wanted anyway:", core, err)
	}
	if marker(t) != "refused backup" || sessions() != 0 {
		t.Error("not restored:", marker(t), sessions())
	}
	if err := s.RestartXrayService(); err == nil {
		t.Error("a restart that fails says nothing")
	}
	clean()

	if core, err := restore(t, good, false); err != nil || core != nil {
		t.Error("the good one:", core, err)
	}
	if marker(t) != "good backup" || !s.xrayService.IsXrayRunning() {
		t.Error("not restored:", marker(t), s.xrayService.IsXrayRunning())
	}
	clean()

	// the power goes while the backup is being tried out
	to := filepath.Join(config.GetDBFolderPath(), "restore-x.db")
	must(t, os.WriteFile(to, bad, 0o600))
	must(t, database.SwapIn(config.GetDBPath(), to))
	must(t, database.InitDB(config.GetDBPath()))
	if marker(t) != "refused backup" {
		t.Error("not swapped")
	}
	must(t, database.CloseDB())
	must(t, os.WriteFile(config.GetDBPath()+"-journal", []byte("of the other database"), 0o600))
	must(t, database.UndoRestore(config.GetDBPath()))
	must(t, database.SwapBack(config.GetDBPath())) // nothing left to undo: opens it
	if marker(t) != "good backup" {
		t.Error("the unfinished restore stayed:", marker(t))
	}
	must(t, database.UndoRestore(config.GetDBPath()))
	must(t, session.EndAll(database.GetDB()))
}

func TestRemovedServerStaysOut(t *testing.T) {
	ownPanel(t)
	db := database.GetDB()
	for _, n := range []model.Node{
		{Name: "removed", Status: "active", PublicKey: "k1", Serial: "s1", CertPEM: "c1"},
		{Name: "stays", Status: "active", PublicKey: "k2", Serial: "s2", CertPEM: "c2"},
		{Name: "came back", Status: "revoked", PublicKey: "k3"},
		{Name: "came back", Status: "active", PublicKey: "k3", Serial: "s3"},
	} {
		must(t, db.Create(&n).Error)
	}
	b, err := (&ServerService{}).GetDb()
	must(t, err)
	must(t, db.Model(&model.Node{}).Where("name = 'removed'").Updates(map[string]any{"status": "revoked", "serial": "", "cert_pem": ""}).Error)
	_, err = restore(t, b, true)
	must(t, err)
	var live []string
	must(t, database.GetDB().Model(&model.Node{}).Where("status = 'active' AND serial <> ''").Order("name").Pluck("name", &live).Error)
	if strings.Join(live, ",") != "came back,stays" {
		t.Error(live)
	}
}

func TestBackupWithoutDatabaseIsNoBackup(t *testing.T) {
	ownPanel(t)
	must(t, os.WriteFile(xray.GetConfigPath(), []byte("{}"), 0o600))
	texts := i18n.NewBundle(language.English)
	must(t, texts.AddMessages(language.English, &i18n.Message{ID: "tgbot.messages.backupTime", Other: "time {{ .Time }}"},
		&i18n.Message{ID: "tgbot.messages.backupFailed", Other: "backupFailed"}))
	was := locale.LocalizerBot
	locale.LocalizerBot = i18n.NewLocalizer(texts, "en")
	t.Cleanup(func() { locale.LocalizerBot = was })
	calls := withFakeBot(t, []tgchat.Chat{{ChatID: 7}})
	files := func() (n int, last string) {
		for _, c := range calls() {
			n += len(c.Files)
			if c.Method == "sendMessage" {
				last = c.Fields["text"]
			}
		}
		return n, last
	}
	bot := &Tgbot{}
	bot.sendBackup(7)
	if n, _ := files(); n != 2 {
		t.Fatal("a whole backup has two files, sent:", n)
	}
	must(t, database.CloseDB())
	bot.sendBackup(7)
	if n, last := files(); n != 2 || !strings.Contains(last, "backupFailed") {
		t.Error("files:", n-2, "said:", last)
	}
	must(t, database.InitDB(config.GetDBPath()))
}

func TestBlockedDeviceForgetsWhereItWas(t *testing.T) {
	ownPanel(t)
	db := database.GetDB()
	old := time.Now().Add(-100 * 24 * time.Hour).Unix()
	p := model.Person{Name: "mina", SubID: "sub-mina", Enable: true}
	must(t, db.Create(&p).Error)
	r := DeviceRequest{UserAgent: "someapp/1.0", IP: "192.0.2.1"}
	d := describeDevice(r)
	for _, x := range []model.PersonDevice{
		{PersonId: p.Id, Key: d.Key, UserAgent: d.UserAgent, Blocked: true, LastSeen: old, LastIP: "192.0.2.1"},
		{PersonId: p.Id, Key: "recent", Blocked: true, LastSeen: time.Now().Unix(), LastIP: "192.0.2.2"},
	} {
		must(t, db.Create(&x).Error)
	}
	must(t, db.Create(&model.PersonDay{PersonId: p.Id, Day: "2020-01-03", Up: 7}).Error)
	CleanupPeopleRecords()
	var ds []model.PersonDevice
	must(t, db.Order("id").Find(&ds).Error)
	if len(ds) != 2 || ds[0].LastIP != "" || ds[1].LastIP == "" || ds[0].UserAgent == "" {
		t.Fatalf("%+v", ds)
	}
	if v := (&PersonService{}).CheckDevice("sub-mina", r); v.Allowed || !v.Blocked {
		t.Error("the block is gone:", v)
	}
	var days int64
	db.Model(&model.PersonDay{}).Count(&days)
	if days != 1 {
		t.Error("the usage is gone")
	}
}
