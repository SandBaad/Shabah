package service

// The lists that rules go by: which sites and addresses belong to a country, a
// company or a kind. The core reads them from files beside it. They age, so
// they are fetched anew here, all in one place together with the lists of the
// site filters.
//
// A running core keeps what it has read under the name of the file. A new list
// therefore also gets a name of its own, the rules are given to the core again
// with that name, and nobody's connection is cut.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"

	"google.golang.org/protobuf/encoding/protowire"
)

type coreFile struct {
	name string // beside the core
	repo string
	file string   // in the repository
	must []string // a file without these is not the list
}

// CoreList is what one project publishes.
type CoreList struct {
	Key   string
	files []coreFile

	mu   sync.Mutex
	busy bool
	err  string
}

var (
	// WorldList knows countries (China and Russia among them), companies and apps
	WorldList = &CoreList{Key: "world", files: []coreFile{
		{"geosite.dat", "Loyalsoldier/v2ray-rules-dat", "geosite.dat", []string{"CN", "CATEGORY-RU", "GOOGLE", "TELEGRAM", "CATEGORY-ADS-ALL"}},
		{"geoip.dat", "Loyalsoldier/v2ray-rules-dat", "geoip.dat", []string{"CN", "RU", "IR", "PRIVATE"}},
	}}
	// IranList is far more thorough about Iran, and names harmful sites
	IranList = &CoreList{Key: "iran", files: []coreFile{
		{"geosite_IR.dat", "chocolate4u/Iran-v2ray-rules", "geosite.dat", []string{"IR", "MALWARE", "PHISHING"}},
		{"geoip_IR.dat", "chocolate4u/Iran-v2ray-rules", "geoip.dat", []string{"IR", "PRIVATE"}},
	}}

	coreLists = []*CoreList{WorldList, IranList}

	listWork = make(chan struct{}, 1) // one list at a time: small servers have little memory

	pinMu    sync.Mutex
	listPins = map[string]string{} // file -> the name its newest content has for the running core
	pinsNew  atomic.Bool           // the core does not know them yet

	nightMinute = rand.Intn(120) // not every server at the same moment
)

const (
	pinPrefix   = "shabah-list-"
	listMaxSize = 160 << 20
)

// ListState is one line on the Lists page.
type ListState struct {
	Key     string     `json:"key"`
	On      bool       `json:"on"`
	Sites   int        `json:"sites"`
	IPs     int        `json:"ips"`
	Parts   int        `json:"parts"` // how many lists are inside
	At      int64      `json:"at"`    // when it was last known to be the newest
	Busy    bool       `json:"busy"`
	Error   string     `json:"error"`
	Links   []ListLink `json:"links"`
	Default []string   `json:"default"`
}

// ListsReport is what a server of the network tells the main panel.
type ListsReport struct {
	At    int64  `json:"at"` // of the oldest list
	Busy  bool   `json:"busy,omitempty"`
	Error string `json:"error,omitempty"`
}

// ListsServer is another server of the network.
type ListsServer struct {
	Name string `json:"name"`
	Role string `json:"role"`
	// ok | busy | failed | offline | old
	State string `json:"state"`
	At    int64  `json:"at"`
	Error string `json:"error"`
}

type ListsView struct {
	Lists   []ListState   `json:"lists"`
	Servers []ListsServer `json:"servers"`
	Auto    bool          `json:"auto"`
}

// ---------- reading a list ----------

type listCode struct {
	Code string
	N    int
}

type listCodes struct {
	size  int64
	mtime time.Time
	codes []listCode
}

var codesCache sync.Map // path -> *listCodes

// readCodes tells what is inside such a file without building it in memory.
// It fails on a file that is damaged or cut short.
func readCodes(path string) ([]listCode, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if c, ok := codesCache.Load(path); ok {
		if c := c.(*listCodes); c.size == st.Size() && c.mtime.Equal(st.ModTime()) {
			return c.codes, nil
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	codes, err := scanCodes(b)
	if err != nil {
		return nil, err
	}
	codesCache.Store(path, &listCodes{st.Size(), st.ModTime(), codes})
	return codes, nil
}

func scanCodes(b []byte) ([]listCode, error) {
	bad := errors.New("this is not a list")
	var out []listCode
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, bad
		}
		b = b[n:]
		if num != 1 || typ != protowire.BytesType {
			if n = protowire.ConsumeFieldValue(num, typ, b); n < 0 {
				return nil, bad
			}
			b = b[n:]
			continue
		}
		entry, n := protowire.ConsumeBytes(b)
		if n < 0 {
			return nil, bad
		}
		b = b[n:]
		c := listCode{}
		for len(entry) > 0 {
			num, typ, n := protowire.ConsumeTag(entry)
			if n < 0 {
				return nil, bad
			}
			entry = entry[n:]
			if num == 1 && typ == protowire.BytesType {
				v, n := protowire.ConsumeBytes(entry)
				if n < 0 {
					return nil, bad
				}
				c.Code, entry = strings.ToUpper(string(v)), entry[n:]
				continue
			}
			if n = protowire.ConsumeFieldValue(num, typ, entry); n < 0 {
				return nil, bad
			}
			if num == 2 {
				c.N++
			}
			entry = entry[n:]
		}
		if c.Code != "" {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, bad
	}
	return out, nil
}

func countOf(codes []listCode) int {
	n := 0
	for _, c := range codes {
		n += c.N
	}
	return n
}

// ---------- updating ----------

func listsDir() string { return filepath.Join(config.GetDBFolderPath(), "lists") }

// checkedAt remembers when each file was last found to be the newest.
func checkedAt() map[string]int64 {
	m := map[string]int64{}
	if b, err := os.ReadFile(filepath.Join(listsDir(), "checked.json")); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func (l *CoreList) State() ListState {
	st := ListState{Key: l.Key, On: true}
	seen := checkedAt()
	for _, f := range l.files {
		path := filepath.Join(config.GetBinFolderPath(), f.name)
		codes, err := readCodes(path)
		if err != nil {
			st.Error = f.name + " is missing or damaged"
			continue
		}
		if l == IranList { // the rest of it repeats the other file
			codes = slices.DeleteFunc(slices.Clone(codes), func(c listCode) bool { return c.Code != "IR" })
		}
		if strings.HasPrefix(f.name, "geoip") {
			st.IPs += countOf(codes)
		} else {
			st.Sites += countOf(codes)
		}
		st.Parts += len(codes)
		at := seen[f.name]
		// the panel's own updates bring files along as well
		if fi, err := os.Stat(path); err == nil && fi.ModTime().Unix() > at {
			at = fi.ModTime().Unix()
		}
		if st.At == 0 || at < st.At {
			st.At = at
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	st.Busy = l.busy
	if l.err != "" {
		st.Error = l.err
	}
	return st
}

// Update fetches the newest files in the background.
func (l *CoreList) Update() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.busy {
		return nil
	}
	l.busy, l.err = true, ""
	go func() {
		listWork <- struct{}{}
		defer func() { <-listWork }()
		var errs []error
		for i, f := range l.files {
			urls, own := l.where(i)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			err := f.update(ctx, urls, own)
			cancel()
			if err != nil {
				logger.Warningf("%s was not updated: %v", f.name, err)
				errs = append(errs, err)
			}
		}
		l.mu.Lock()
		l.busy = false
		if err := errors.Join(errs...); err != nil {
			l.err = err.Error()
		}
		l.mu.Unlock()
		kickRules()
	}()
	return nil
}

func (f *coreFile) urls() []string {
	return []string{
		"https://github.com/" + f.repo + "/releases/latest/download/" + f.file,
		"https://cdn.jsdelivr.net/gh/" + f.repo + "@release/" + f.file,
	}
}

func (f *coreFile) update(ctx context.Context, urls []string, own bool) error {
	dir := config.GetBinFolderPath()
	dst := filepath.Join(dir, f.name)
	have, _, _ := fileSHA256(dst)
	part := filepath.Join(dir, pinPrefix+f.name+".part")
	defer os.Remove(part)
	var last error
	for _, u := range urls {
		want := fetchSum(ctx, u+".sha256sum")
		if want != "" && want == have {
			return f.checked()
		}
		if last = fetchFile(ctx, u, part); last != nil {
			continue
		}
		got, _, err := fileSHA256(part)
		if err != nil {
			return err
		}
		if want != "" && got != want {
			last = fmt.Errorf("the download from %s is damaged", hostOf(u))
			continue
		}
		if got == have {
			return f.checked()
		}
		if last = f.sound(part, dst, own); last != nil {
			continue
		}
		if err := f.install(part, dst, got); err != nil {
			return err
		}
		logger.Infof("%s is new", f.name)
		return f.checked()
	}
	return last
}

// sound refuses a file that would leave rules without their list.
func (f *coreFile) sound(next, now string, own bool) error {
	b, err := os.ReadFile(next)
	if err != nil {
		return err
	}
	codes, err := scanCodes(b)
	if err != nil {
		return fmt.Errorf("%s: %w", f.name, err)
	}
	for _, m := range f.must {
		if !own && !slices.ContainsFunc(codes, func(c listCode) bool { return c.Code == m && c.N > 0 }) {
			return fmt.Errorf("the new %s has nothing about %s; the old one stays", f.name, m)
		}
	}
	old, err := readCodes(now)
	if err != nil {
		return nil // anything whole is better
	}
	if n, o := countOf(codes), countOf(old); n < o/2 && !own {
		return fmt.Errorf("the new %s has only %d entries instead of %d; the old one stays", f.name, n, o)
	}
	// a rule that names a list the file no longer has would keep the core from starting
	for _, c := range usedCodes(f.name) {
		if slices.ContainsFunc(old, func(x listCode) bool { return x.Code == c }) && !slices.ContainsFunc(codes, func(x listCode) bool { return x.Code == c }) {
			return fmt.Errorf("the new %s has no %s, which one of your rules uses; the old one stays", f.name, strings.ToLower(c))
		}
	}
	return nil
}

func (f *coreFile) install(part, dst, sum string) error {
	pin := pinPrefix + sum[:16] + ".dat"
	pinPath := filepath.Join(filepath.Dir(dst), pin)
	os.Remove(pinPath)
	if err := os.Chmod(part, 0o644); err != nil {
		return err
	}
	if err := os.Link(part, pinPath); err != nil {
		b, err := os.ReadFile(part)
		if err == nil {
			err = writeWhole(pinPath, b)
		}
		if err != nil {
			return err
		}
	}
	if err := os.Rename(part, dst); err != nil {
		os.Remove(pinPath)
		return err
	}
	pinMu.Lock()
	defer pinMu.Unlock()
	if old := listPins[f.name]; old != "" && old != pin {
		os.Remove(filepath.Join(filepath.Dir(dst), old)) // the core has read it long ago
	}
	listPins[f.name] = pin
	pinsNew.Store(true)
	return nil
}

func (f *coreFile) checked() error {
	pinMu.Lock()
	defer pinMu.Unlock()
	m := checkedAt()
	m[f.name] = time.Now().Unix()
	if err := os.MkdirAll(listsDir(), 0o755); err != nil {
		return err
	}
	b, _ := json.Marshal(m)
	return writeWhole(filepath.Join(listsDir(), "checked.json"), b)
}

func fetchSum(ctx context.Context, url string) string {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ""
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if w := strings.Fields(string(b)); resp.StatusCode == http.StatusOK && len(w) > 0 && len(w[0]) == 64 {
		return strings.ToLower(w[0])
	}
	return ""
}

func fetchFile(ctx context.Context, url, dst string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := time.AfterFunc(time.Minute, cancel)
	defer idle.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("no answer from %s", hostOf(url))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answers %s", hostOf(url), resp.Status)
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	buf := make([]byte, 128<<10)
	for total := int64(0); ; {
		n, err := resp.Body.Read(buf)
		idle.Reset(time.Minute)
		if n > 0 {
			if total += int64(n); total > listMaxSize {
				return fmt.Errorf("the file from %s is too large", hostOf(url))
			}
			if _, err := out.Write(buf[:n]); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return out.Close()
		}
		if err != nil {
			return fmt.Errorf("the download from %s stopped halfway", hostOf(url))
		}
	}
}

// ---------- the names in rules ----------

// listRef splits what a rule says about a list: "geosite:cn", "!geoip:ir",
// "ext:geosite_IR.dat:ir".
func listRef(s string) (not, file, code string, ok bool) {
	rest := strings.TrimLeft(s, "!")
	not = s[:len(s)-len(rest)]
	for _, k := range []struct{ prefix, file string }{{"geosite:", "geosite.dat"}, {"geoip:", "geoip.dat"}} {
		if c, found := strings.CutPrefix(rest, k.prefix); found {
			return not, k.file, c, true
		}
	}
	for _, k := range []string{"ext:", "ext-domain:", "ext-site:", "ext-ip:"} {
		if c, found := strings.CutPrefix(rest, k); found {
			file, code, ok = strings.Cut(c, ":")
			return not, file, code, ok
		}
	}
	return "", "", "", false
}

// eachRef visits every such name in a rule and may replace it.
func eachRef(rule any, f func(string) string) {
	m, _ := rule.(map[string]any)
	for _, k := range []string{"domain", "domains", "ip", "source", "sourceIP", "localIP"} {
		switch v := m[k].(type) {
		case []any:
			for i, x := range v {
				if s, ok := x.(string); ok {
					v[i] = f(s)
				}
			}
		case string:
			l := strings.Split(v, ",")
			for i := range l {
				l[i] = f(strings.TrimSpace(l[i]))
			}
			m[k] = strings.Join(l, ",")
		}
	}
}

// pinRules names the newest lists in rules on their way to the core.
func pinRules(rules []any) []any {
	pinMu.Lock()
	defer pinMu.Unlock()
	if len(listPins) == 0 {
		return rules
	}
	for _, r := range rules {
		eachRef(r, func(s string) string {
			if not, file, code, ok := listRef(s); ok && listPins[file] != "" {
				return not + "ext:" + listPins[file] + ":" + code
			}
			return s
		})
	}
	return rules
}

func pinRule(b []byte) []byte {
	var r any
	if json.Unmarshal(b, &r) != nil {
		return b
	}
	pinRules([]any{r})
	if out, err := json.Marshal(r); err == nil {
		return out
	}
	return b
}

// usedCodes are the lists of a file that the admin's rules name.
func usedCodes(file string) []string {
	rules, err := (&RoutingRuleService{}).dbRules()
	if err != nil {
		return nil
	}
	var out []string
	for _, r := range rules {
		eachRef(r, func(s string) string {
			if _, f, code, ok := listRef(s); ok && f == file {
				code, _, _ = strings.Cut(strings.TrimLeft(code, "!"), "@")
				out = append(out, strings.ToUpper(code))
			}
			return s
		})
	}
	return out
}

// DropOldPins clears what an earlier run left. The core starts after this and
// reads the files under their plain names.
func DropOldPins() {
	old, _ := filepath.Glob(filepath.Join(config.GetBinFolderPath(), pinPrefix+"*"))
	for _, f := range old {
		os.Remove(f)
	}
}

// ---------- everything at once ----------

// UpdateLists fetches one list, or with "all" every list in use, here and on
// the other servers of the network.
func UpdateLists(key string) error {
	switch key {
	case "all":
		if err := (&SettingService{}).setInt("listsAsked", int(time.Now().Unix())); err != nil {
			return err
		}
		return updateOwnLists()
	case "ads", "adult":
		f := AdFilter
		if key == "adult" {
			f = AdultFilter
		}
		if !f.On() {
			return ErrAdsOff
		}
		return f.Update()
	}
	for _, l := range coreLists {
		if l.Key == key {
			return l.Update()
		}
	}
	return errors.New("unknown list")
}

func updateOwnLists() error {
	var errs []error
	for _, f := range siteFilters {
		if f.On() {
			errs = append(errs, f.Update())
		}
	}
	for _, l := range coreLists {
		errs = append(errs, l.Update())
	}
	return errors.Join(errs...)
}

func listsAsked() int64 {
	at, _ := (&SettingService{}).getInt("listsAsked")
	return int64(at)
}

func ListsAuto() bool {
	on, _ := (&SettingService{}).getBool("listsAuto")
	return on
}

func SetListsAuto(on bool) error { return (&SettingService{}).setBool("listsAuto", on) }

// nightly runs the update once a night, some time between three and five.
func nightly(now time.Time) {
	if !ListsAuto() {
		return
	}
	if loc, err := (&SettingService{}).GetTimeLocation(); err == nil {
		now = now.In(loc)
	}
	from := time.Date(now.Year(), now.Month(), now.Day(), 3, 0, 0, 0, now.Location())
	if now.Before(from.Add(time.Duration(nightMinute)*time.Minute)) || now.After(from.Add(3*time.Hour)) || listsAsked() >= from.Unix() {
		return
	}
	logger.Info("the lists are updated for the night")
	if err := UpdateLists("all"); err != nil {
		logger.Warning("the lists: ", err)
	}
}

// followLists does on this server what the main panel did at that time.
func followLists(asked int64) {
	if asked == 0 || asked <= listsAsked() {
		return
	}
	if err := (&SettingService{}).setInt("listsAsked", int(asked)); err != nil {
		return
	}
	logger.Info("the main panel updates the lists of its servers")
	if err := updateOwnLists(); err != nil {
		logger.Warning("the lists: ", err)
	}
}

func listStates() []ListState {
	out := []ListState{}
	for _, f := range siteFilters {
		s := f.State()
		out = append(out, ListState{Key: f.column, On: s.On, Sites: s.Domains, At: s.At, Busy: s.Busy, Error: s.Error, Parts: 1})
	}
	for _, l := range coreLists {
		out = append(out, l.State())
	}
	for i := range out {
		out[i].Links, out[i].Default = linksOf(out[i].Key), defaultLinks(out[i].Key)
	}
	return out
}

func listsReport() *ListsReport {
	r := &ListsReport{}
	for _, l := range listStates() {
		if !l.On {
			continue
		}
		r.Busy = r.Busy || l.Busy
		if l.Error != "" && r.Error == "" {
			r.Error = l.Error
		}
		if r.At == 0 || l.At < r.At {
			r.At = l.At
		}
	}
	return r
}

// Lists is the whole page.
func Lists() *ListsView {
	v := &ListsView{Lists: listStates(), Servers: []ListsServer{}, Auto: ListsAuto()}
	var nodes []model.Node
	database.GetDB().Where("status = ?", "active").Order("id").Find(&nodes)
	for _, n := range nodes {
		var info struct {
			Slim  bool         `json:"slim"`
			Lists *ListsReport `json:"lists"`
		}
		_ = json.Unmarshal([]byte(n.Info), &info)
		if info.Slim {
			continue // it has no rules, so nothing here concerns it
		}
		s := ListsServer{Name: n.Name, Role: n.Role, State: "old"}
		if l := info.Lists; l != nil {
			s.State, s.At, s.Error = "ok", l.At, l.Error
			if l.Error != "" {
				s.State = "failed"
			}
			if l.Busy {
				s.State = "busy"
			}
		}
		if time.Since(time.Unix(n.LastSeen, 0)) > nodeOnlineFor {
			s.State = "offline"
		}
		v.Servers = append(v.Servers, s)
	}
	return v
}

// ListName is one list a rule can name.
type ListName struct {
	Value string `json:"v"`
	N     int    `json:"n"`
}

// ListNames are all of them, for the search in rules.
func ListNames() map[string][]ListName {
	out := map[string][]ListName{"site": {}, "ip": {}}
	known := map[string]bool{}
	add := func(kind, file, prefix string, all bool, more ...string) {
		codes, err := readCodes(filepath.Join(config.GetBinFolderPath(), file))
		if err != nil {
			return
		}
		for _, c := range codes {
			code := strings.ToLower(c.Code)
			if all || !known[kind+code] || slices.Contains(more, code) {
				known[kind+code] = true
				out[kind] = append(out[kind], ListName{prefix + code, c.N})
			}
		}
	}
	add("site", "geosite.dat", "geosite:", true)
	add("ip", "geoip.dat", "geoip:", true)
	// the second file repeats most of the first; only what is better there
	add("site", "geosite_IR.dat", "ext:geosite_IR.dat:", false, "ir", "category-ads-all", "social")
	add("ip", "geoip_IR.dat", "ext:geoip_IR.dat:", false, "ir")
	return out
}
