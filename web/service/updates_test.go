package service

import (
	"archive/zip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
)

func TestVersionLess(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"1.7.2", "1.8.0", true}, {"1.10.0", "1.9.9", false}, {"v1.7.2", "1.7.2", false}, {"dev", "1.8.0", false}, {"1.7.2", "../../x", false},
		{"1.11.0-dev.1", "1.11.0", true}, {"1.11.0", "1.11.0-dev.9", false}, {"1.11.0-dev.2", "1.11.0-dev.10", true}, {"1.10.5", "1.11.0-dev.1", true}, {"1.11.0-dev", "1.12.0", false}, {"1.11.0-dev.1/../x", "1.12.0", false}} {
		if versionLess(c.a, c.b) != c.want {
			t.Errorf("versionLess(%s, %s) != %v", c.a, c.b, c.want)
		}
	}
}

func TestParseDigest(t *testing.T) {
	h := strings.Repeat("ab", 32)
	for _, in := range []string{"MD5= 00\nSHA2-256= " + h + "\nSHA2-512= " + h + h + "\n", h + "  file.tar.gz\n", strings.ToUpper(h)} {
		if got := parseDigest(in); got != h {
			t.Errorf("parseDigest(%q) = %q", in, got)
		}
	}
	if parseDigest("not found") != "" {
		t.Error("accepted text without a hash")
	}
}

// A broken connection is continued, and a wrong file is never accepted.
func TestDownloadResumesAndVerifies(t *testing.T) {
	body := strings.Repeat("shabah", 50000)
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls++; calls == 1 {
			w.Header().Set("Content-Length", "300000")
			_, _ = w.Write([]byte(body[:100000]))
			panic(http.ErrAbortHandler)
		}
		if calls == 2 && r.Header.Get("Range") != "bytes=100000-" {
			t.Errorf("did not continue: %q", r.Header.Get("Range"))
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}))
	defer srv.Close()
	dir := t.TempDir()
	want := filepath.Join(dir, "want")
	_ = os.WriteFile(want, []byte(body), 0o600)
	sum, _, _ := fileSHA256(want)
	dst := filepath.Join(dir, "got")
	if err := download(context.Background(), srv.Client(), srv.URL, dst, sum); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := fileSHA256(dst); got != sum || calls != 2 {
		t.Fatalf("wrong content or %d calls", calls)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	bad := filepath.Join(dir, "bad")
	if err := download(ctx, srv.Client(), srv.URL, bad, strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted a file with the wrong checksum")
	}
	if _, err := os.Stat(bad); err == nil {
		t.Fatal("kept a damaged file")
	}
}

func report(t *testing.T, id int, version string, rep NodeUpdateReport, seen time.Time) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"update": rep})
	if err := database.GetDB().Model(&model.Node{}).Where("id = ?", id).
		Updates(map[string]any{"version": version, "info": string(b), "last_seen": seen.Unix(), "status": "active"}).Error; err != nil {
		t.Fatal(err)
	}
}

// The order of a rollout: one at a time, backups before exits before entries,
// a failure stops everybody, and servers that are away do not block the rest.
func TestRolloutOrder(t *testing.T) {
	defer func(v string) { firstDevVersion = v }(firstDevVersion)
	firstDevVersion = "0.0.1" // also when this build is a test version
	newClusterForTest(t)
	t.Setenv("XUI_DB_FOLDER", t.TempDir())
	roll = &rollout{sent: map[int]handover{}, files: map[string]*UpdateFile{}, fetching: map[string]bool{}, fetchErr: map[string]fetchFailure{}}
	_ = os.MkdirAll(updateDir(), 0o700)
	for _, k := range []string{updateCore, updatePanel} {
		v := "26.12.1"
		if k == updatePanel {
			v = config.GetVersion()
		}
		_ = os.WriteFile(filepath.Join(updateDir(), k), nil, 0o600)
		roll.files[fileKey(k, v, "amd64")] = &UpdateFile{Kind: k, Version: v, Name: k, SHA256: strings.Repeat("a", 64)}
	}
	db := database.GetDB()
	ids := map[string]int{}
	for _, r := range []string{"entry", "exit", "backup"} {
		n := &model.Node{Name: r, Role: r, Status: "active", PublicKey: r, Serial: r}
		if err := db.Create(n).Error; err != nil {
			t.Fatal(err)
		}
		ids[r] = n.Id
	}
	s := &RolloutService{}
	_ = s.settingService.setString("netCoreTarget", "26.12.1")
	now, cur := time.Now(), config.GetVersion()
	old := NodeUpdateReport{Platform: "amd64", Core: "26.11.9"}
	done := NodeUpdateReport{Platform: "amd64", Core: "26.12.1"}
	all := func() {
		for _, id := range ids {
			report(t, id, cur, old, now)
		}
	}
	expect := func(what string, want string) {
		t.Helper()
		for r, id := range ids {
			if got := s.OrderFor(id) != nil; got != (r == want) {
				t.Errorf("%s: order for %s = %v", what, r, got)
			}
		}
	}
	all()
	expect("start", "backup")
	report(t, ids["backup"], cur, done, now)
	s.OrderFor(ids["backup"])
	expect("backup done", "exit")

	failed := old
	failed.Last = &UpdateResult{Kind: updateCore, Version: "26.12.1", Attempt: s.attempt(), Error: "refused"}
	report(t, ids["exit"], cur, failed, now)
	expect("exit failed", "")
	if v, err := s.View(); err != nil || !v.Paused || !strings.Contains(v.Error, "refused") {
		t.Errorf("the failure is not shown: %+v %v", v, err)
	}
	if err := s.Retry(); err != nil {
		t.Fatal(err)
	}
	expect("after retry", "exit")

	report(t, ids["exit"], cur, old, now.Add(-time.Hour)) // went away
	roll.turnNode = 0
	expect("exit offline", "entry")

	// an older Shabah is replaced before its Xray, unless it cannot do that
	all()
	roll.turnNode = 0
	report(t, ids["backup"], "0.0.1", old, now)
	if o := s.OrderFor(ids["backup"]); s.unasked() != 1 || o == nil || o.Kind != updateCore {
		t.Errorf("nobody was asked yet: %d, %+v", s.unasked(), o)
	}
	_ = s.Answer("0.0.1", true)
	if s.unasked() != 1 {
		t.Error("an answer about another version counts")
	}
	_ = s.Answer(cur, true)
	if o := s.OrderFor(ids["backup"]); o == nil || o.Kind != updatePanel {
		t.Errorf("expected a panel order, got %+v", o)
	}
	_ = s.SetAuto(false)
	if o := s.OrderFor(ids["backup"]); o == nil || o.Kind != updateCore {
		t.Errorf("auto update is off, got %+v", o)
	}
	if s.unasked() != 0 {
		t.Error("asked again after a no")
	}
	_ = s.SetAuto(true)
	if o := s.OrderFor(ids["backup"]); o == nil || o.Kind != updatePanel {
		t.Errorf("always follow, got %+v", o)
	}

	// what the admin sees of it
	row := func(name string) NodeUpdateView {
		t.Helper()
		rows, _ := (&SelfUpdateService{}).fleet()
		for _, r := range rows {
			if r.Name == name {
				return r
			}
		}
		return NodeUpdateView{}
	}
	is := func(name, state string, percent int) {
		t.Helper()
		if r := row(name); r.State != state || r.Percent != percent {
			t.Errorf("%s is %q %d%%, want %q %d%%", name, r.State, r.Percent, state, percent)
		}
	}
	is("backup", "downloading", 15)
	c := &counted{ReadSeeker: strings.NewReader(strings.Repeat("x", 200)), node: ids["backup"], size: 200}
	_, _ = c.Seek(0, io.SeekEnd) // http.ServeContent asks for the size this way
	_, _ = c.Seek(0, io.SeekStart)
	_, _ = c.Read(make([]byte, 100))
	is("backup", "downloading", 50)
	_, _ = c.Read(make([]byte, 100))
	is("backup", "installing", 90)
	is("exit", "ok", 100) // same Shabah already, its Xray does not matter here
	report(t, ids["exit"], "0.0.1", old, now)
	is("exit", "waiting", 0)
	fleet := (&SelfUpdateService{}).fleet
	if rows, st := fleet(); st != "running" || len(rows) != 4 {
		t.Errorf("fleet is %q with %d rows", st, len(rows))
	}
	broken := old
	broken.Last = &UpdateResult{Kind: updatePanel, Version: cur, Attempt: s.attempt(), Error: "no space"}
	report(t, ids["backup"], "0.0.1", broken, now)
	if _, st := fleet(); st != "failed" {
		t.Errorf("a failed server makes it %q", st)
	}
	report(t, ids["backup"], "0.0.1", old, now)
	fleet()
	report(t, ids["exit"], "0.0.1", old, now.Add(-time.Hour)) // nobody waits for a server that is away
	report(t, ids["backup"], cur, old, now)
	if _, st := fleet(); st != "done" {
		t.Errorf("everyone is ready, but it is %q", st)
	}
	is("exit", "offline", 0)
	fleetWas.done = time.Time{}
	if _, st := fleet(); st != "" {
		t.Errorf("it never ends: %q", st)
	}

	// this panel itself goes first
	selfUp.phase, selfUp.target, selfUp.file = "downloading", "999.0.0", filepath.Join(updateDir(), "f")
	defer func() { selfUp.phase, selfUp.target, selfUp.file = "", "", "" }()
	_ = os.WriteFile(selfUp.file+".part", make([]byte, 40), 0o600)
	arriving.Store(selfUp.file+".part", int64(100))
	rows, st := fleet()
	if st != "running" || len(rows) != 4 || rows[0].State != "downloading" || rows[0].Percent != 34 || rows[1].State != "waiting" {
		t.Errorf("own update: %q %+v", st, rows)
	}
	_ = s.SetAuto(false)
	_ = s.Answer("999.0.0", false)
	if rows, _ := fleet(); len(rows) != 1 {
		t.Errorf("only this panel was asked for, got %d rows", len(rows))
	}
}

// The swap script with a fake systemctl: a version that reports back stays, one
// that does not is replaced by the old files and the old database.
func TestPanelSwapScript(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	for _, good := range []bool{true, false} {
		d := t.TempDir()
		p := func(n string) string { return filepath.Join(d, n) }
		write := func(n, v string) {
			_ = os.MkdirAll(filepath.Dir(p(n)), 0o755)
			if err := os.WriteFile(p(n), []byte(v), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		write("app/shabah", "old")
		write("app.next/x-ui/shabah", "new")
		write("app.next/x-ui/shabah.service", "new unit")
		write("app.next/x-ui/x-ui.sh", "new cmd")
		write("unit", "old unit")
		write("cmd", "old cmd")
		write("data/x-ui.db", "old db")
		start := `[ "$1" = start ] && grep -q new "$INSTALL/shabah" && echo migrated > "$DB"` + "\n"
		if good {
			start += `[ "$1" = start ] && touch "$OK"` + "\n"
		}
		write("path/systemctl", "#!/bin/bash\n"+start+"exit 0\n")
		write("path/sleep", "#!/bin/bash\nexit 0\n")
		write("swap.sh", panelSwapScript)
		cmd := exec.Command("bash", p("swap.sh"))
		cmd.Env = append(os.Environ(), "PATH="+p("path")+":"+os.Getenv("PATH"), "INSTALL="+p("app"), "ROOT="+p("app.next/x-ui"), "UNIT=shabah",
			"UNITFILE="+p("unit"), "CMD="+p("cmd"), "DB="+p("data/x-ui.db"), "KEEP="+p("keep"), "OK="+p("ok"), "RESULT="+p("result"), "FAILED=failed")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		want := map[string]string{"app/shabah": "new", "unit": "new unit", "cmd": "new cmd", "data/x-ui.db": "migrated\n"}
		if !good {
			want = map[string]string{"app/shabah": "old", "unit": "old unit", "cmd": "old cmd", "data/x-ui.db": "old db", "result": "failed"}
		}
		for n, v := range want {
			if b, _ := os.ReadFile(p(n)); string(b) != v {
				t.Errorf("good=%v: %s = %q, want %q", good, n, b, v)
			}
		}
		for _, n := range []string{"app.old", "app.next"} {
			if _, err := os.Stat(p(n)); err == nil {
				t.Errorf("good=%v: %s was left behind", good, n)
			}
		}
	}
}

func fakeCore(t *testing.T, version, onRun string) string {
	t.Helper()
	script := "#!/bin/bash\nif [ \"$1\" = -version ]; then echo \"Xray " + version + " (Xray, Penetrates Everything.)\"; exit 0; fi\n" + onRun + "\n"
	name := filepath.Join(t.TempDir(), "core.zip")
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	w, _ := z.Create("xray")
	_, _ = w.Write([]byte(script))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	return name
}

// The running core survives a version that refuses the configuration and one
// that passes the test but dies after starting.
func TestInstallCoreGoesBack(t *testing.T) {
	newClusterForTest(t)
	t.Setenv("XUI_BIN_FOLDER", t.TempDir())
	coreSettleTime = time.Second
	const stay = `[ "$2" = -test ] && exit 0; exec sleep 60`
	s := &XrayService{}
	if err := InstallCore(fakeCore(t, "1.0.0", stay), "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if s.IsXrayRunning() {
		t.Fatal("a stopped core was started")
	}
	if err := s.RestartXray(true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.StopXray() })
	time.Sleep(200 * time.Millisecond)
	for _, c := range []struct{ what, version, run, text string }{
		{"wrong file", "9.9.9", stay, "not 1.2.0"},
		{"refuses config", "1.2.0", `echo "bad config"; exit 23`, "bad config"},
		{"dies", "1.2.0", `[ "$2" = -test ] && exit 0; sleep 0.3; exit 1`, "previous version is running again"},
	} {
		err := InstallCore(fakeCore(t, c.version, c.run), "1.2.0")
		if err == nil || !strings.Contains(err.Error(), c.text) {
			t.Errorf("%s: %v", c.what, err)
		}
		if v := InstalledCoreVersion(); v != "1.0.0" || !s.IsXrayRunning() {
			t.Errorf("%s: version %s, running %v", c.what, v, s.IsXrayRunning())
		}
	}
	if err := InstallCore(fakeCore(t, "1.2.0", stay), "1.2.0"); err != nil || InstalledCoreVersion() != "1.2.0" || !s.IsXrayRunning() {
		t.Errorf("good version: %v, %s", err, InstalledCoreVersion())
	}
}
