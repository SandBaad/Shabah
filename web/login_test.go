package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/iplimit"
	"github.com/alireza0/x-ui/web/global"
	"github.com/alireza0/x-ui/web/service"

	"github.com/gin-gonic/gin"
	"github.com/robfig/cron/v3"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

const cookieName = "shabah_login"

type panel struct {
	t *testing.T
	e *gin.Engine
}

// browser keeps the cookies of one person.
type browser struct {
	p   *panel
	jar map[string]string
	set []*http.Cookie // of the last answer
}

type answer struct {
	Status  int
	Success bool
	Msg     string
	Obj     json.RawMessage
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newPanel(t *testing.T) *panel {
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	ok(t, database.InitDB(config.GetDBPath()))
	t.Cleanup(func() { _ = database.CloseDB() })
	ok(t, (&service.UserService{}).UpdateFirstUser("owner", "first-password"))
	ok(t, (&service.SettingService{}).SetBasePath("/p/"))
	p := &panel{t: t}
	p.start()
	return p
}

func (p *panel) start() {
	s := &Server{ipLimitFw: iplimit.NewFirewall(), cron: cron.New(cron.WithSeconds())}
	global.SetWebServer(s)
	e, err := s.initRouter(false)
	ok(p.t, err)
	p.e = e
}

// restart is the panel stopped and started again on the same database.
func (p *panel) restart() {
	ok(p.t, database.CloseDB())
	ok(p.t, database.InitDB(config.GetDBPath()))
	p.start()
}

func (p *panel) browser() *browser { return &browser{p: p, jar: map[string]string{}} }

// copy is what somebody has who got hold of the cookies.
func (b *browser) copy() *browser {
	c := b.p.browser()
	for k, v := range b.jar {
		c.jar[k] = v
	}
	return c
}

func (b *browser) send(r *http.Request) answer {
	b.p.t.Helper()
	r.Header.Set("X-Requested-With", "XMLHttpRequest")
	for k, v := range b.jar {
		r.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	w := httptest.NewRecorder()
	b.p.e.ServeHTTP(w, r)
	b.set = w.Result().Cookies()
	for _, c := range b.set {
		if c.MaxAge < 0 {
			delete(b.jar, c.Name)
		} else {
			b.jar[c.Name] = c.Value
		}
	}
	a := answer{Status: w.Code}
	_ = json.Unmarshal(w.Body.Bytes(), &a)
	return a
}

func (b *browser) post(path string, kv ...string) answer {
	b.p.t.Helper()
	v := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	r := httptest.NewRequest(http.MethodPost, "/p/"+path, strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return b.send(r)
}

func (b *browser) login(password string, code ...string) bool {
	b.p.t.Helper()
	kv := []string{"username", "owner", "password", password}
	if len(code) > 0 {
		kv = append(kv, "twoFactorCode", code[0])
	}
	return b.post("login", kv...).Success
}

func (b *browser) in() bool {
	b.p.t.Helper()
	a := b.post("xui/setting/security/status")
	if a.Status != http.StatusOK && a.Status != http.StatusUnauthorized {
		b.p.t.Errorf("status %d", a.Status)
	}
	return a.Status == http.StatusOK && a.Success
}

func (a answer) asksAgain() bool { return strings.Contains(string(a.Obj), "confirmLogin") }

// old makes every login one of an hour ago.
func old(t *testing.T) {
	ok(t, database.GetDB().Model(&model.AdminSession{}).Where("1 = 1").Update("fresh_at", time.Now().Add(-time.Hour).Unix()).Error)
}

func expect(t *testing.T, what string, got, want bool) {
	t.Helper()
	if got != want {
		t.Errorf("%s: %v, want %v", what, got, want)
	}
}

func TestCookieHoldsNothing(t *testing.T) {
	p := newPanel(t)
	b := p.browser()
	expect(t, "wrong password", b.login("nope"), false)
	expect(t, "login", b.login("first-password"), true)
	if len(b.jar) != 1 || len(b.jar[cookieName]) != 43 {
		t.Errorf("cookies: %v", b.jar)
	}
	c := b.set[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/p/" || c.Secure {
		t.Errorf("%+v", c)
	}
	file, err := os.ReadFile(config.GetDBPath())
	ok(t, err)
	for _, secret := range []string{b.jar[cookieName], "first-password"} {
		if bytes.Contains(file, []byte(secret)) {
			t.Error("in the database as it is: a secret of", len(secret), "characters")
		}
	}
	// behind a proxy on this server that speaks HTTPS
	r := httptest.NewRequest(http.MethodPost, "/p/login", strings.NewReader("username=owner&password=first-password"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("X-Forwarded-Proto", "https")
	r.RemoteAddr = "127.0.0.1:1"
	b.send(r)
	expect(t, "secure behind HTTPS", len(b.set) == 1 && b.set[0].Secure, true)
}

func TestSessionsEnd(t *testing.T) {
	p := newPanel(t)
	phone, laptop := p.browser(), p.browser()
	expect(t, "login", phone.login("first-password") && laptop.login("first-password"), true)

	kept := phone.copy()
	phone.send(httptest.NewRequest(http.MethodGet, "/p/logout", nil))
	expect(t, "after logout", phone.in(), false)
	expect(t, "a copy after logout", kept.in(), false)
	expect(t, "the other one after that", laptop.in(), true)

	p.restart()
	expect(t, "a restart logs nobody out", laptop.in(), true)
	expect(t, "nor lets anybody back in", kept.in(), false)

	phone.login("first-password")
	kept = laptop.copy()
	a := laptop.post("xui/setting/updateUser", "oldUsername", "owner", "oldPassword", "first-password", "newUsername", "owner", "newPassword", "second-password")
	expect(t, "password changed", a.Success, true)
	expect(t, "who changed it", laptop.in(), true)
	expect(t, "with the cookie from before", kept.in(), false)
	expect(t, "the phone", phone.in(), false)
	expect(t, "the old password", phone.login("first-password"), false)
	expect(t, "the new one", phone.login("second-password"), true)

	ok(t, (&service.UserService{}).UpdateFirstUser("owner", "from-the-terminal"))
	expect(t, "after a change in the terminal", phone.in() || laptop.in(), false)
	phone.login("from-the-terminal")
	ok(t, (&service.SettingService{}).ResetSettings())
	expect(t, "after the settings were reset", phone.in(), false)
}

func TestSessionsRunOut(t *testing.T) {
	p := newPanel(t)
	ok(t, database.GetDB().Create(&model.Setting{Key: "sessionMaxAge", Value: "5"}).Error)
	p.start()
	b := p.browser()
	b.login("first-password")
	if b.set[0].MaxAge != 300 {
		t.Error("cookie for", b.set[0].MaxAge)
	}
	var s model.AdminSession
	ok(t, database.GetDB().First(&s).Error)
	if left := s.ExpiresAt - time.Now().Unix(); left < 290 || left > 300 {
		t.Error("session for", left)
	}
	ok(t, database.GetDB().Model(&s).Where("hash = ?", s.Hash).Update("expires_at", time.Now().Unix()-1).Error)
	expect(t, "after its time, with the cookie kept", b.in(), false)
}

func TestOldCookiesOpenNothing(t *testing.T) {
	p := newPanel(t)
	b := p.browser()
	b.jar["session"], b.jar["shabah"] = "MTc5ODYyMzI5MnxEWDhFQVFMX2dBQUJFQUVRQUFB", "x"
	expect(t, "logged in", b.in(), false)
	if len(b.jar) != 0 {
		t.Error("they stay in the browser:", b.jar)
	}
	expect(t, "login", b.login("first-password"), true)
	b.jar[cookieName] = "x" + b.jar[cookieName][1:]
	expect(t, "with another token", b.in(), false)
}

func TestPasswordOnceMore(t *testing.T) {
	p := newPanel(t)
	b := p.browser()
	b.login("first-password")
	expect(t, "right after the login", b.post("xui/setting/security/setup").Success, true)
	old(t)
	for _, path := range []string{"setting/security/setup", "setting/security/confirm", "setting/security/guard", "setting/security/passkey/registerBegin", "setting/security/passkey/delete"} {
		a := b.post("xui/" + path)
		expect(t, path, a.asksAgain() && !a.Success, true)
	}
	for _, path := range []string{"server/importDB", "xui/API/server/importDB"} {
		expect(t, path, b.post(path).asksAgain(), true)
	}
	expect(t, "everything else goes on", b.in(), true)
	expect(t, "wrong password", b.post("xui/setting/security/again", "password", "nope").Success, false)
	expect(t, "still asked", b.post("xui/setting/security/setup").asksAgain(), true)
	expect(t, "right password", b.post("xui/setting/security/again", "password", "first-password").Success, true)
	expect(t, "then it works", b.post("xui/setting/security/setup").Success, true)
	expect(t, "nobody without a login", p.browser().post("xui/setting/security/again", "password", "first-password").Status == http.StatusUnauthorized, true)
}

func TestTwoStepLogin(t *testing.T) {
	p := newPanel(t)
	b, other := p.browser(), p.browser()
	b.login("first-password")
	other.login("first-password")
	setup := func() string {
		a := b.post("xui/setting/security/setup")
		var s service.TwoFactorSetup
		_ = json.Unmarshal(a.Obj, &s)
		return s.Secret
	}
	code := func(secret string, steps int) string {
		c, err := service.TOTPCodeAt(secret, time.Now().Add(time.Duration(steps)*30*time.Second))
		ok(t, err)
		return c
	}
	secret := setup()
	a := b.post("xui/setting/security/confirm", "code", code(secret, -1))
	var backup []string
	_ = json.Unmarshal(a.Obj, &backup)
	expect(t, "turned on", a.Success && len(backup) == 10, true)
	expect(t, "who turned it on", b.in(), true)
	expect(t, "everybody else", other.in(), false)

	expect(t, "another app while it is on", b.post("xui/setting/security/setup").Success || b.post("xui/setting/security/confirm", "code", code(secret, 0)).Success, false)
	expect(t, "without a code", other.login("first-password"), false)
	now := code(secret, 0)
	expect(t, "with the code", other.login("first-password", now), true)
	expect(t, "with the same again", p.browser().login("first-password", now), false)
	p.restart()
	expect(t, "and after a restart", p.browser().login("first-password", now), false)
	expect(t, "a backup code", p.browser().login("first-password", backup[0]), true)
	expect(t, "the same again", p.browser().login("first-password", backup[0]), false)

	old(t)
	expect(t, "password without a code", b.post("xui/setting/security/again", "password", "first-password").Success, false)
	expect(t, "password with one", b.post("xui/setting/security/again", "password", "first-password", "code", backup[1]).Success, true)

	expect(t, "off without a code", b.post("xui/setting/security/disable", "code", "000").Success, false)
	expect(t, "off", b.post("xui/setting/security/disable", "code", backup[2]).Success, true)
	expect(t, "who turned it off", b.in(), true)
	expect(t, "everybody else", other.in(), false)
	expect(t, "login", other.login("first-password"), true)
}

func TestPasskeyTakenAway(t *testing.T) {
	p := newPanel(t)
	b, other := p.browser(), p.browser()
	b.login("first-password")
	other.login("first-password")
	ok(t, database.GetDB().Create(&model.Setting{Key: "passkeys", Value: `[{"id":"lost","name":"old phone","rpId":"localhost"}]`}).Error)
	expect(t, "one that is not there", b.post("xui/setting/security/passkey/delete", "id", "x").Success, false)
	expect(t, "that ends nothing", other.in(), true)
	expect(t, "taken away", b.post("xui/setting/security/passkey/delete", "id", "lost").Success, true)
	expect(t, "who did it", b.in(), true)
	expect(t, "everybody else", other.in(), false)
}

func TestLoginGuard(t *testing.T) {
	p := newPanel(t)
	b := p.browser()
	b.login("first-password")
	for i := 0; i < 5; i++ {
		b.post("xui/setting/security/again", "password", "nope")
	}
	defer (&service.SecurityService{}).Unblock("192.0.2.1")
	expect(t, "the right one after five wrong ones", b.post("xui/setting/security/again", "password", "first-password").Success, false)
	expect(t, "a login from there", p.browser().login("first-password"), false)
	expect(t, "the session itself", b.in(), true)
}

func upload(b *browser, file []byte, query ...string) answer {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	f, _ := w.CreateFormFile("db", "x-ui.db")
	_, _ = f.Write(file)
	w.Close()
	r := httptest.NewRequest(http.MethodPost, "/p/server/importDB"+strings.Join(query, ""), &body)
	r.Header.Set("Content-Type", w.FormDataContentType())
	return b.send(r)
}

func TestBackupAndRestore(t *testing.T) {
	p := newPanel(t)
	b := p.browser()
	b.login("first-password")
	r := httptest.NewRequest(http.MethodGet, "/p/server/getDb", nil)
	r.AddCookie(&http.Cookie{Name: cookieName, Value: b.jar[cookieName]})
	w := httptest.NewRecorder()
	p.e.ServeHTTP(w, r)
	backup := w.Body.Bytes()
	name := filepath.Join(t.TempDir(), "backup.db")
	ok(t, os.WriteFile(name, backup, 0o600))
	ok(t, database.ValidatePanelDB(name))
	var s model.AdminSession
	ok(t, database.GetDB().First(&s).Error)
	if bytes.Contains(backup, []byte(s.Hash)) {
		t.Error("a session is in the backup")
	}
	if left, _ := filepath.Glob(filepath.Join(config.GetDBFolderPath(), "copy-*")); len(left) > 0 {
		t.Error("left behind:", left)
	}

	b.post("xui/setting/updateUser", "oldUsername", "owner", "oldPassword", "first-password", "newUsername", "owner", "newPassword", "second-password")
	kept := b.copy()
	// not a panel's: it would come up with the default login
	expect(t, "a file that is none", upload(b, []byte("hello")).Success, false)
	expect(t, "still logged in", b.in(), true)

	// there is no core here to start: that is told, and nothing has changed
	a := upload(b, backup)
	expect(t, "without a core", !a.Success && strings.Contains(string(a.Obj), "coreRefuses"), true)
	expect(t, "the login from before", b.in() && kept.in() && p.browser().login("second-password"), true)
	expect(t, "wanted anyway", upload(b, backup, "?anyway=1").Success, true)
	expect(t, "after the restore", b.in() || kept.in(), false)
	expect(t, "the password of the backup", b.login("first-password"), true)
	if st, err := os.Stat(config.GetDBPath()); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Error("permissions after the restore:", st.Mode(), err)
	}
}

func TestStrangeDatabaseIsRefused(t *testing.T) {
	p := newPanel(t)
	b := p.browser()
	b.login("first-password")
	for name, sql := range map[string]string{"no tables of ours": "DROP TABLE x.users", "no login": "DELETE FROM x.users"} {
		to := filepath.Join(t.TempDir(), "strange.db")
		ok(t, database.GetDB().Exec("VACUUM INTO ?", to).Error)
		ok(t, database.GetDB().Connection(func(tx *gorm.DB) error {
			return errors.Join(tx.Exec("ATTACH ? AS x", to).Error, tx.Exec(sql).Error, tx.Exec("DETACH x").Error)
		}))
		file, err := os.ReadFile(to)
		ok(t, err)
		expect(t, name, upload(b, file).Success, false)
		expect(t, name+": nothing changed", b.in() && p.browser().login("first-password"), true)
	}
}

func TestPasswordsFromBefore(t *testing.T) {
	p := newPanel(t)
	stored := func() string {
		var u model.User
		ok(t, database.GetDB().First(&u).Error)
		return u.Password
	}
	set := func(v string) { ok(t, database.GetDB().Exec("UPDATE users SET password = ?", v).Error) }
	set("kept as it was")
	if runtime.GOOS != "windows" {
		ok(t, os.Chmod(config.GetDBPath(), 0o644))
	}
	p.restart()
	h := stored()
	expect(t, "a hash now", strings.HasPrefix(h, "$argon2id$"), true)
	expect(t, "the same password", p.browser().login("kept as it was"), true)
	expect(t, "the hash is no password", p.browser().login(h), false)
	p.restart()
	expect(t, "left alone after that", stored() == h, true)
	if st, err := os.Stat(config.GetDBPath()); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Error("permissions:", st.Mode(), err)
	}
	b, _ := bcrypt.GenerateFromPassword([]byte("from 3x-ui"), bcrypt.MinCost)
	set(string(b))
	p.restart()
	expect(t, "bcrypt", p.browser().login("from 3x-ui"), true)
	expect(t, "is ours after the login", strings.HasPrefix(stored(), "$argon2id$"), true)
	expect(t, "and still works", p.browser().login("from 3x-ui"), true)
}

func TestBusyDatabaseLogsNobodyOut(t *testing.T) {
	p := newPanel(t)
	b := p.browser()
	b.login("first-password")
	ok(t, database.GetDB().Exec("ALTER TABLE admin_sessions RENAME TO away").Error)
	a := b.post("xui/setting/security/status")
	if a.Status != http.StatusServiceUnavailable || len(b.jar) != 1 {
		t.Error(a.Status, b.jar)
	}
	ok(t, database.GetDB().Exec("ALTER TABLE away RENAME TO admin_sessions").Error)
	expect(t, "afterwards", b.in(), true)
}
