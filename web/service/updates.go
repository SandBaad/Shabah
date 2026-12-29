package service

// Installing a new Xray core or a new Shabah on this server. Nothing that is
// running is touched before the new files were downloaded, checked and tried,
// and whatever does not come up is put back.

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/xray"
)

const (
	updateCore  = "core"
	updatePanel = "panel"

	maxUpdateFile = 300 << 20
)

var (
	// Shabah also has test versions: 1.11.0-dev.2 comes before 1.11.0
	versionRe = regexp.MustCompile(`^v?\d{1,4}\.\d{1,4}\.\d{1,4}(-dev\.\d{1,4})?$`)
	sha256Re  = regexp.MustCompile(`(?i)\b[0-9a-f]{64}\b`)

	// overridden by tests
	coreReleaseURL  = "https://github.com/XTLS/Xray-core/releases/download"
	panelReleaseURL = "https://github.com/SandBaad/Shabah/releases/download"
	coreSettleTime  = 4 * time.Second
	coreGlance      = 1200 * time.Millisecond // after a press on the button

	ErrBadVersion = errors.New("this is not a version number")
	ErrUpdateBusy = errors.New("another update is running on this server")

	installMu sync.Mutex // one installation at a time
)

// UpdateFile is one verified release file. The node gets it from its main
// panel and checks it against the hash in the (authenticated) order.
type UpdateFile struct {
	Kind    string `json:"kind"`
	Version string `json:"version"`
	Name    string `json:"name"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	// raised by "try again", so a node repeats a version that failed before
	Attempt int `json:"attempt"`
}

func trimV(v string) string { return strings.TrimPrefix(strings.TrimSpace(v), "v") }

// IsDevVersion reports whether this is a test version.
func IsDevVersion(v string) bool { return strings.Contains(v, "-dev.") }

// versionLess compares versions; anything unreadable is not less.
func versionLess(a, b string) bool {
	x, ok := versionParts(a)
	y, ok2 := versionParts(b)
	if !ok || !ok2 {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] < y[i]
		}
	}
	return false
}

// versionParts makes x.y.z[-dev.n] comparable; without -dev it is the last one.
func versionParts(v string) (p [4]int, ok bool) {
	if !versionRe.MatchString(v) {
		return p, false
	}
	num, dev, isDev := strings.Cut(trimV(v), "-dev.")
	for i, s := range strings.Split(num, ".") {
		p[i], _ = strconv.Atoi(s)
	}
	p[3] = 1 << 30
	if isDev {
		p[3], _ = strconv.Atoi(dev)
	}
	return p, true
}

// platform names this build the way the releases do (armv7, amd64, ...).
func platform() string {
	if runtime.GOARCH != "arm" {
		return runtime.GOARCH
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "GOARM" && len(s.Value) > 0 {
				return "armv" + s.Value[:1]
			}
		}
	}
	return "armv5" // runs on every ARM
}

var coreAssets = map[string]string{
	"amd64": "Xray-linux-64.zip", "arm64": "Xray-linux-arm64-v8a.zip", "armv7": "Xray-linux-arm32-v7a.zip",
	"armv6": "Xray-linux-arm32-v6.zip", "armv5": "Xray-linux-arm32-v5.zip", "386": "Xray-linux-32.zip", "s390x": "Xray-linux-s390x.zip",
}

func updateDir() string { return filepath.Join(config.GetDBFolderPath(), "updates") }

func fileSHA256(name string) (string, int64, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// parseDigest finds the SHA-256 in an Xray .dgst file or a sha256sum file.
func parseDigest(b string) string {
	lines := strings.Split(b, "\n")
	for _, l := range lines {
		if u := strings.ToUpper(l); strings.Contains(u, "SHA2-256") || strings.Contains(u, "SHA256") {
			if m := sha256Re.FindString(l); m != "" {
				return strings.ToLower(m)
			}
		}
	}
	if len(lines) > 0 {
		return strings.ToLower(sha256Re.FindString(lines[0]))
	}
	return ""
}

func httpText(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %s", path.Base(url), resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return string(b), err
}

// download saves url to dst, continuing where a broken connection stopped, and
// accepts the file only if its hash is right.
func download(ctx context.Context, c *http.Client, url, dst, sum string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if got, _, err := fileSHA256(dst); err == nil && got == sum {
		return nil
	}
	part := dst + ".part"
	var last error
	for try := 0; try < 8; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(min(try*3, 15)) * time.Second):
			}
		}
		if last = downloadPart(ctx, c, url, part); last != nil {
			continue
		}
		got, _, err := fileSHA256(part)
		if err != nil {
			return err
		}
		if got != sum {
			os.Remove(part)
			last = errors.New("the downloaded file is damaged (checksum mismatch)")
			continue
		}
		return os.Rename(part, dst)
	}
	return last
}

func downloadPart(ctx context.Context, c *http.Client, url, part string) error {
	// a link that stops sending is dropped after a minute and continued
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := time.AfterFunc(time.Minute, cancel)
	defer idle.Stop()

	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	have, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		have = 0
		if err := f.Truncate(0); err != nil {
			return err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
	case http.StatusPartialContent:
	case http.StatusRequestedRangeNotSatisfiable:
		return nil // already complete; the checksum decides
	default:
		return fmt.Errorf("download failed: %s", resp.Status)
	}
	if resp.ContentLength > 0 {
		arriving.Store(part, have+resp.ContentLength)
	}
	buf := make([]byte, 64<<10)
	for total := have; ; {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			idle.Reset(time.Minute)
			if total += int64(n); total > maxUpdateFile {
				return errors.New("the file is too large")
			}
			if _, err := f.Write(buf[:n]); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return f.Sync()
		}
		if err != nil {
			return err
		}
	}
}

// FetchRelease downloads one release file from GitHub and checks it.
func FetchRelease(ctx context.Context, kind, version, plat string) (*UpdateFile, error) {
	if !versionRe.MatchString(version) {
		return nil, ErrBadVersion
	}
	var url, digest, name string
	switch kind {
	case updateCore:
		asset, ok := coreAssets[plat]
		if !ok {
			return nil, fmt.Errorf("no Xray build for %q", plat)
		}
		url = coreReleaseURL + "/v" + trimV(version) + "/" + asset
		digest, name = url+".dgst", "core-"+trimV(version)+"-"+plat+".zip"
	case updatePanel:
		if _, ok := coreAssets[plat]; !ok {
			return nil, fmt.Errorf("no Shabah build for %q", plat)
		}
		url = panelReleaseURL + "/" + trimV(version) + "/x-ui-linux-" + plat + ".tar.gz"
		digest, name = url+".sha256", "panel-"+trimV(version)+"-"+plat+".tar.gz"
	default:
		return nil, errors.New("unknown file")
	}
	dst := filepath.Join(updateDir(), name)
	sumFile := dst + ".sha256"
	sum := ""
	if b, err := os.ReadFile(sumFile); err == nil {
		sum = parseDigest(string(b))
	}
	if sum == "" {
		text, err := httpText(ctx, digest)
		if err != nil {
			return nil, fmt.Errorf("checksum of version %s: %w", version, err)
		}
		if sum = parseDigest(text); sum == "" {
			return nil, errors.New("the release has no readable checksum")
		}
		if err := os.MkdirAll(updateDir(), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(sumFile, []byte(sum+"\n"), 0o600); err != nil {
			return nil, err
		}
	}
	if err := download(ctx, http.DefaultClient, url, dst, sum); err != nil {
		return nil, err
	}
	st, err := os.Stat(dst)
	if err != nil {
		return nil, err
	}
	return &UpdateFile{Kind: kind, Version: trimV(version), Name: name, SHA256: sum, Size: st.Size()}, nil
}

// cleanUpdateDir forgets files nobody asked for lately.
func cleanUpdateDir(keep time.Duration) {
	es, _ := os.ReadDir(updateDir())
	for _, e := range es {
		if n := e.Name(); !strings.HasPrefix(n, "core-") && !strings.HasPrefix(n, "panel-") {
			continue
		}
		if i, err := e.Info(); err == nil && time.Since(i.ModTime()) > keep {
			os.RemoveAll(filepath.Join(updateDir(), e.Name()))
		}
	}
}

// ---------- Xray core

var coreVer struct {
	sync.Mutex
	mod  time.Time
	size int64
	v    string
}

var coreVersionRe = regexp.MustCompile(`Xray (\d+\.\d+\.\d+)`)

func binaryCoreVersion(bin string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "-version").CombinedOutput()
	if m := coreVersionRe.FindSubmatch(out); m != nil {
		return string(m[1]), nil
	}
	if err == nil {
		err = errors.New("no version in its answer")
	}
	return "", err
}

// InstalledCoreVersion is the version of the Xray file on disk, running or not.
func InstalledCoreVersion() string {
	st, err := os.Stat(xray.GetBinaryPath())
	if err != nil {
		return ""
	}
	coreVer.Lock()
	defer coreVer.Unlock()
	if coreVer.v == "" || !st.ModTime().Equal(coreVer.mod) || st.Size() != coreVer.size {
		v, err := binaryCoreVersion(xray.GetBinaryPath())
		if err != nil {
			return ""
		}
		coreVer.v, coreVer.mod, coreVer.size = v, st.ModTime(), st.Size()
	}
	return coreVer.v
}

func lastLine(b []byte) string {
	l := strings.Split(strings.TrimSpace(string(b)), "\n")
	s := strings.TrimSpace(l[len(l)-1])
	if len(s) > 300 {
		s = s[len(s)-300:]
	}
	return s
}

// prepareCore unpacks the new core next to the running one and lets it check
// this server's own configuration. The running core is not touched.
func prepareCore(zipFile, version string) (string, error) {
	z, err := zip.OpenReader(zipFile)
	if err != nil {
		return "", err
	}
	defer z.Close()
	src, err := z.Open("xray")
	if err != nil {
		return "", err
	}
	defer src.Close()
	next := xray.GetBinaryPath() + ".new"
	os.Remove(next)
	dst, err := os.OpenFile(next, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(dst, io.LimitReader(src, maxUpdateFile))
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	fail := func(err error) (string, error) { os.Remove(next); return "", err }
	if err != nil {
		return fail(err)
	}
	got, err := binaryCoreVersion(next)
	if err != nil {
		return fail(fmt.Errorf("the new Xray does not run on this server: %w", err))
	}
	if got != trimV(version) {
		return fail(fmt.Errorf("the file holds Xray %s, not %s", got, trimV(version)))
	}
	cfg, err := (&XrayService{}).GetXrayConfig()
	if err != nil {
		return fail(err)
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return fail(err)
	}
	probe := next + ".json"
	if err := os.WriteFile(probe, b, 0o600); err != nil {
		return fail(err)
	}
	defer os.Remove(probe)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, next, "run", "-test", "-c", probe).CombinedOutput(); err != nil {
		return fail(fmt.Errorf("Xray %s refuses this server's configuration: %s", got, lastLine(out)))
	}
	return next, nil
}

// startCore starts Xray, again if it runs, and watches it for a while: a
// configuration it cannot use makes it leave right away.
func startCore(s *XrayService, watch time.Duration) error {
	if s.IsXrayRunning() {
		_ = s.StopXray()
		for i := 0; i < 50 && s.IsXrayRunning(); i++ {
			time.Sleep(100 * time.Millisecond) // its ports must be free first
		}
	}
	if err := s.RestartXray(true); err != nil {
		return err
	}
	for end := time.Now().Add(watch); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if err := s.GetXrayErr(); err != nil {
			return fmt.Errorf("%w: %s", err, s.GetXrayResult())
		}
	}
	if !s.IsXrayRunning() {
		return errors.New("it stopped right after starting")
	}
	return nil
}

// InstallCore switches this server to the Xray in zipFile. If the new one does
// not stay up, the old one is back within seconds.
func InstallCore(zipFile, version string) error {
	if !installMu.TryLock() {
		return ErrUpdateBusy
	}
	defer installMu.Unlock()
	next, err := prepareCore(zipFile, version)
	if err != nil {
		return err
	}
	s := &XrayService{}
	wasRunning := s.IsXrayRunning()
	cur := xray.GetBinaryPath()
	old := cur + ".old"
	os.Remove(old)
	hadOld := os.Rename(cur, old) == nil
	if err := os.Rename(next, cur); err != nil {
		if hadOld {
			_ = os.Rename(old, cur)
		}
		return err
	}
	if !wasRunning {
		os.Remove(old) // stopped on purpose (or a relay only): only the file changes
		return nil
	}
	if err := startCore(s, coreSettleTime); err != nil {
		if !hadOld {
			return err
		}
		logger.Warningf("Xray %s did not start, going back: %v", version, err)
		os.Remove(cur)
		if rerr := os.Rename(old, cur); rerr != nil {
			return fmt.Errorf("Xray %s did not start (%v) and the old one could not be restored: %w", version, err, rerr)
		}
		if rerr := startCore(s, coreSettleTime); rerr != nil {
			return fmt.Errorf("Xray %s did not start (%v); the old one is back but reports: %w", version, err, rerr)
		}
		return fmt.Errorf("Xray %s did not start, so the previous version is running again: %w", version, err)
	}
	os.Remove(old)
	logger.Infof("Xray is now version %s", version)
	return nil
}

// ---------- Shabah itself

const updateResultFile = "result.json"

// UpdateResult is what the update script leaves for the panel it started.
type UpdateResult struct {
	Kind    string `json:"kind"`
	Version string `json:"version"`
	Attempt int    `json:"attempt"`
	Error   string `json:"error,omitempty"`
}

func loadUpdateResult() *UpdateResult {
	b, err := os.ReadFile(filepath.Join(updateDir(), updateResultFile))
	if err != nil {
		return nil
	}
	var r UpdateResult
	if json.Unmarshal(b, &r) != nil {
		return nil
	}
	return &r
}

func saveUpdateResult(r UpdateResult) {
	b, _ := json.Marshal(r)
	_ = os.MkdirAll(updateDir(), 0o700)
	_ = os.WriteFile(filepath.Join(updateDir(), updateResultFile), b, 0o600)
}

// selfUpdateBlock says why this server cannot replace its own panel ("" = it can).
func selfUpdateBlock() string {
	exe, err := os.Executable()
	if err != nil || filepath.Base(exe) != "shabah" {
		return "not installed with the Shabah installer"
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil || os.Getenv("INVOCATION_ID") == "" {
		return "not running as a systemd service (Docker images are updated by pulling the new image)"
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return "systemd-run is missing"
	}
	return ""
}

func untar(file, dir string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(io.LimitReader(gz, 2*maxUpdateFile))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if !filepath.IsLocal(h.Name) {
			return fmt.Errorf("bad path in the archive: %q", h.Name)
		}
		to := filepath.Join(dir, h.Name)
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(to, 0o755)
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
				return err
			}
			var out *os.File
			if out, err = os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o755); err != nil {
				return err
			}
			_, err = io.Copy(out, tr)
			if cerr := out.Close(); err == nil {
				err = cerr
			}
		default:
			err = fmt.Errorf("unexpected entry in the archive: %q", h.Name)
		}
		if err != nil {
			return err
		}
	}
}

func copyFile(from, to string, mode os.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// stagePanel unpacks a release beside the installation and tries it.
func stagePanel(tarball, version, install string) (string, error) {
	stage := install + ".next"
	if err := os.RemoveAll(stage); err != nil {
		return "", err
	}
	fail := func(err error) (string, error) { os.RemoveAll(stage); return "", err }
	if err := untar(tarball, stage); err != nil {
		return fail(err)
	}
	root := filepath.Join(stage, "x-ui")
	bin := filepath.Join(root, "shabah")
	if err := os.Rename(filepath.Join(root, "x-ui"), bin); err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "-v").CombinedOutput()
	if err != nil {
		return fail(fmt.Errorf("the new Shabah does not run on this server: %w", err))
	}
	if f := strings.Fields(lastLine(out)); len(f) == 0 || trimV(f[len(f)-1]) != trimV(version) {
		return fail(fmt.Errorf("the file holds another version: %s", lastLine(out)))
	}
	// the core stays the one that is running here; its version is ordered separately
	if runtime.GOARCH == "arm" {
		_ = os.Rename(filepath.Join(root, "bin", "xray-linux-"+platform()), filepath.Join(root, "bin", "xray-linux-arm"))
	}
	if cur, err := filepath.Abs(xray.GetBinaryPath()); err == nil {
		if _, err := os.Stat(cur); err == nil {
			if err := copyFile(cur, filepath.Join(root, "bin", xray.GetBinaryName()), 0o755); err != nil {
				return fail(err)
			}
		}
	}
	return root, nil
}

// The swap runs outside the panel, because the panel is what is being
// replaced. The new one has to report (a joined server: to its main panel) within three minutes
// ($OK appears); otherwise the old files and the old database come back.
const panelSwapScript = `#!/bin/bash
# Written by Shabah for one update; safe to delete.
sleep 2
rm -rf "$INSTALL.old" "$KEEP"; mkdir -p "$KEEP"
systemctl stop "$UNIT"
rm -f "$OK" # after the stop: the old panel writes it as well
cp -a "$DB"* "$KEEP/" 2>/dev/null
[ -f "$UNITFILE" ] && cp -a "$UNITFILE" "$KEEP/unit"
[ -f "$CMD" ] && cp -a "$CMD" "$KEEP/cmd"
if ! mv "$INSTALL" "$INSTALL.old" || ! mv "$ROOT" "$INSTALL"; then
  [ -d "$INSTALL" ] || mv "$INSTALL.old" "$INSTALL"
  printf '%s' "$FAILED" > "$RESULT"
  systemctl start "$UNIT"; exit 1
fi
[ -f "$INSTALL/shabah.service" ] && cp -f "$INSTALL/shabah.service" "$UNITFILE"
[ -f "$INSTALL/x-ui.sh" ] && cp -f "$INSTALL/x-ui.sh" "$CMD" && chmod +x "$CMD"
systemctl daemon-reload
systemctl start "$UNIT"
for i in $(seq 1 90); do
  if [ -f "$OK" ]; then rm -rf "$INSTALL.old" "$INSTALL.next" "$KEEP"; exit 0; fi
  sleep 2
done
systemctl stop "$UNIT"
rm -rf "$INSTALL"; mv "$INSTALL.old" "$INSTALL"
rm -f "$DB"-wal "$DB"-shm "$DB"-journal
cp -a "$KEEP/$(basename "$DB")"* "$(dirname "$DB")/" 2>/dev/null
[ -f "$KEEP/unit" ] && cp -a "$KEEP/unit" "$UNITFILE"
[ -f "$KEEP/cmd" ] && cp -a "$KEEP/cmd" "$CMD"
printf '%s' "$FAILED" > "$RESULT"
rm -rf "$INSTALL.next"
systemctl daemon-reload
systemctl start "$UNIT"
`

func panelOKFile() string { return filepath.Join(updateDir(), "panel-started") }
func coreRanFile() string { return filepath.Join(updateDir(), "core-ran") }

// InstallPanel replaces Shabah on this server and restarts it.
func InstallPanel(tarball, version string, attempt int) error {
	if why := selfUpdateBlock(); why != "" {
		return errors.New(why)
	}
	if !installMu.TryLock() {
		return ErrUpdateBusy
	}
	defer installMu.Unlock()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	install := filepath.Dir(exe)
	root, err := stagePanel(tarball, version, install)
	if err != nil {
		return err
	}
	// a panel whose Xray ran before has to get it running again to be accepted
	os.Remove(coreRanFile())
	if (&XrayService{}).IsXrayRunning() {
		_ = os.WriteFile(coreRanFile(), nil, 0o600)
	}
	script := filepath.Join(updateDir(), "swap.sh")
	if err := os.WriteFile(script, []byte(panelSwapScript), 0o700); err != nil {
		return err
	}
	failed, _ := json.Marshal(UpdateResult{Kind: updatePanel, Version: trimV(version), Attempt: attempt,
		Error: "the new version did not report back, so the previous one was restored"})
	args := []string{"--collect", "--unit=shabah-update"}
	for k, v := range map[string]string{
		"INSTALL": install, "ROOT": root, "UNIT": "shabah", "UNITFILE": "/etc/systemd/system/shabah.service", "CMD": "/usr/bin/shabah",
		"DB": config.GetDBPath(), "KEEP": filepath.Join(updateDir(), "keep"), "OK": panelOKFile(),
		"RESULT": filepath.Join(updateDir(), updateResultFile), "FAILED": string(failed),
	} {
		args = append(args, "--setenv="+k+"="+v)
	}
	out, err := exec.Command("systemd-run", append(args, "/bin/bash", script)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("cannot start the update: %s", lastLine(out))
	}
	logger.Infof("Shabah %s is being installed; the panel restarts now", version)
	return nil
}
