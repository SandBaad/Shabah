package service

// Site filters: ads, and adult content. For the clients who have one the core
// closes connections to the addresses on a list. Nothing is installed on the
// phone.
//
// The addresses come from public lists. They are fetched here, put together
// into one file for the core and swapped in while it runs. What an app loads
// from the same address as its content (YouTube does that with its ads) cannot
// be told apart on a server and stays.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/util/json_util"
	"github.com/alireza0/x-ui/xray"

	"github.com/xtls/xray-core/common/geodata"
	"google.golang.org/protobuf/proto"
)

// SiteFilter decides whose connections are cleaned and keeps its list new.
type SiteFilter struct {
	settingService SettingService

	column  string // of a person: 1 has it, -1 does not, 0 like everybody
	on, all string // names of the settings
	dir     string // beside the database
	prefix  string // of the list's file; also tells its rule from others
	sources []adSource

	mu   sync.Mutex
	busy bool
	err  string
	last time.Time // the last download that began
	told time.Time // when a problem was last put in the log
}

var (
	// AdFilter closes ads and trackers. Clients may turn it on and off themselves.
	AdFilter = &SiteFilter{column: "ads", on: "adBlock", all: "adBlockAll", dir: "adblock", prefix: "shabah-ads-", sources: adSources}
	// AdultFilter hides adult content. It is for children, so only the admin decides.
	AdultFilter = &SiteFilter{column: "adult", on: "adultBlock", all: "adultBlockAll", dir: "adultblock", prefix: "shabah-adult-", sources: adultSources}

	siteFilters = []*SiteFilter{AdFilter, AdultFilter}
)

const (
	adsCode    = "ads"            // of the one list inside such a file
	adsRetry   = 10 * time.Minute // after a first download that failed
	adsMaxSize = 40 << 20
)

type adSource struct {
	urls []string // the same list, wherever it can be had
	min  int      // fewer addresses than this is not the list; 0: it may be missing
}

var adSources = []adSource{
	// HaGeZi Multi Normal, GPL-3.0: made anew every day, careful about what people need
	{min: 30000, urls: []string{
		"https://raw.githubusercontent.com/hagezi/dns-blocklists/main/wildcard/multi-onlydomains.txt",
		"https://cdn.jsdelivr.net/gh/hagezi/dns-blocklists@latest/wildcard/multi-onlydomains.txt",
	}},
	// PersianBlocker, AGPL-3.0: ad networks of Persian sites
	{urls: []string{
		"https://raw.githubusercontent.com/MasterKia/PersianBlocker/main/PersianBlockerAds-Domains.txt",
		"https://cdn.jsdelivr.net/gh/MasterKia/PersianBlocker@main/PersianBlockerAds-Domains.txt",
	}},
}

var adultSources = []adSource{
	{min: 50000, urls: []string{
		"https://raw.githubusercontent.com/hagezi/dns-blocklists/main/wildcard/nsfw-onlydomains.txt",
		"https://cdn.jsdelivr.net/gh/hagezi/dns-blocklists@latest/wildcard/nsfw-onlydomains.txt",
	}},
	// search engines that cannot be held to a safe search
	{urls: []string{
		"https://raw.githubusercontent.com/hagezi/dns-blocklists/main/wildcard/nosafesearch-onlydomains.txt",
		"https://cdn.jsdelivr.net/gh/hagezi/dns-blocklists@latest/wildcard/nosafesearch-onlydomains.txt",
	}},
}

// safeSearch sends a search engine's address to the one its maker offers for
// this: the same search, without adult results.
var safeSearch = []struct{ tag, to, match string }{
	{"shabah-safe-google", "forcesafesearch.google.com", `regexp:^www\.google\.[a-z]{2,3}(\.[a-z]{2})?$`},
	{"shabah-safe-bing", "strict.bing.com", "full:www.bing.com"},
	{"shabah-safe-duck", "safe.duckduckgo.com", "domain:duckduckgo.com"},
}

// A list is somebody else's work. Should one of these ever get into it, by a
// mistake or on purpose, phones would stop working; so an entry that would
// close one of them is left out.
var adsNever = []string{
	"google.com", "www.google.com", "googleapis.com", "gstatic.com", "googlevideo.com", "youtube.com", "ytimg.com", "ggpht.com", "gmail.com", "googleusercontent.com", "android.com", "play.google.com",
	"apple.com", "icloud.com", "mzstatic.com", "push.apple.com", "microsoft.com", "windows.com", "live.com", "office.com", "windowsupdate.com",
	"facebook.com", "fbcdn.net", "instagram.com", "cdninstagram.com", "whatsapp.com", "whatsapp.net", "telegram.org", "t.me", "telegram.me", "x.com", "twitter.com", "twimg.com", "tiktok.com", "snapchat.com", "discord.com", "discord.gg", "signal.org",
	"netflix.com", "nflxvideo.net", "spotify.com", "scdn.co", "twitch.tv", "soundcloud.com", "amazon.com", "cloudfront.net", "amazonaws.com", "akamaihd.net", "akamaized.net", "cloudflare.com", "fastly.net", "jsdelivr.net", "github.com", "githubusercontent.com",
	"openai.com", "chatgpt.com", "wikipedia.org", "linkedin.com", "reddit.com", "paypal.com", "steampowered.com", "digikala.com", "divar.ir", "snapp.ir", "shaparak.ir", "aparat.com", "eitaa.com", "bale.ai", "rubika.ir",
}

// SiteList is the list in use.
type SiteList struct {
	File    string `json:"file"`
	Before  string `json:"before"` // the one it replaced; the core may still hold it
	Sum     string `json:"sum"`
	Domains int    `json:"domains"`
	At      int64  `json:"at"` // when it was last asked for
}

// SiteFilterState is what the panel shows.
type SiteFilterState struct {
	On      bool   `json:"on"`
	All     bool   `json:"all"`
	Domains int    `json:"domains"`
	At      int64  `json:"at"`
	Busy    bool   `json:"busy"`
	Error   string `json:"error"`
	Clients int    `json:"clients"` // who have it on
	Of      int    `json:"of"`
}

var (
	ErrAdsOff     = errors.New("ad blocking is switched off")
	ErrAdsTooSoon = errors.New("wait a moment and try again")
	errNoList     = errors.New("there is no list yet")

	adsKick = make(chan struct{}, 1)

	adsChoice sync.Map // subscription id -> when its owner last pressed the button
)

func (s *SiteFilter) On() bool {
	on, err := s.settingService.getBool(s.on)
	return err == nil && on
}

// All reports whether everybody has it who did not turn it off.
func (s *SiteFilter) All() bool {
	all, err := s.settingService.getBool(s.all)
	return err == nil && all
}

// For reports whether a client's connections are cleaned.
func (s *SiteFilter) For(p *model.Person) bool {
	has := p.Ads
	if s == AdultFilter {
		has = p.Adult
	}
	return s.On() && (has > 0 || has == 0 && s.All())
}

func (s *SiteFilter) State() SiteFilterState {
	st := SiteFilterState{On: s.On(), All: s.All()}
	if l := s.readList(); l != nil {
		st.Domains, st.At = l.Domains, l.At
	}
	s.mu.Lock()
	st.Busy, st.Error = s.busy, s.err
	s.mu.Unlock()
	if st.On && st.Domains > 0 && !st.Busy && st.Error == "" && s.lost() {
		st.Error = "the file of this list is missing; it is fetched again"
	}
	db := database.GetDB()
	var n, of int64
	db.Model(&model.Person{}).Count(&of)
	db.Model(&model.Person{}).Where(s.who(st.All)).Count(&n)
	st.Clients, st.Of = int(n), int(of)
	return st
}

// who is the condition for the people who have it.
func (s *SiteFilter) who(all bool) string {
	if all {
		return s.column + " >= 0"
	}
	return s.column + " > 0"
}

// Save switches it for the whole panel. The first time, the list is fetched.
func (s *SiteFilter) Save(on, all bool) error {
	was := s.On()
	if err := s.settingService.setBool(s.all, all); err != nil {
		return err
	}
	if err := s.settingService.setBool(s.on, on); err != nil {
		return err
	}
	if on && !was && needsSniffing() {
		// only a restart changes how a running inbound looks at connections
		isNeedXrayRestart.Store(true)
	}
	if on && s.asset() == "" {
		return s.Update()
	}
	s.changed()
	return nil
}

// Set changes one client only where that differs from what they have now, so
// that saving a form does not turn "like everybody" into a choice.
func (s *SiteFilter) Set(id int, on bool) error {
	var p model.Person
	if database.GetDB().First(&p, id).Error != nil {
		return ErrPersonUnknown
	}
	if !s.On() || s.For(&p) == on {
		return nil
	}
	return s.Choose(id, on)
}

// Choose is the button of one client.
func (s *SiteFilter) Choose(id int, on bool) error {
	v := -1
	if on {
		v = 1
	}
	res := database.GetDB().Model(&model.Person{}).Where("id = ?", id).Updates(s.choice(v))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrPersonUnknown
	}
	s.changed()
	return nil
}

func (s *SiteFilter) choice(v int) map[string]any {
	m := map[string]any{s.column: v}
	if s == AdFilter {
		m["ads_at"] = time.Now().UnixMilli()
	}
	return m
}

// ChooseBySub is the same button on the client's own page.
func (s *SiteFilter) ChooseBySub(subID string, on bool) error {
	if !s.On() {
		return ErrAdsOff
	}
	var p model.Person
	if subID == "" || database.GetDB().Where("sub_id = ?", subID).First(&p).Error != nil {
		return ErrPersonUnknown
	}
	now := time.Now()
	if at, ok := adsChoice.Load(subID); ok && now.Sub(at.(time.Time)) < time.Second {
		return ErrAdsTooSoon
	}
	adsChoice.Store(subID, now)
	if err := s.Choose(p.Id, on); err != nil {
		return err
	}
	return noteForMain(database.GetDB(), noteAds, p.Id, "")
}

// changed lets the core know soon, several changes at once.
func (s *SiteFilter) changed() { kickRules() }

func kickRules() {
	select {
	case adsKick <- struct{}{}:
	default:
	}
}

// StartSiteFilters keeps the running core in step with who has them, also when
// clients come, go or get new configs elsewhere in the panel.
func StartSiteFilters(ctx context.Context) {
	go func() {
		tick := time.NewTicker(15 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			case <-adsKick:
				time.Sleep(200 * time.Millisecond)
			}
			if err := (&XrayService{}).applyFilters(); err != nil {
				logger.Warning("site filters: ", err)
			}
			nightly(time.Now())
			for _, s := range siteFilters {
				if s.On() && s.asset() == "" {
					s.mu.Lock()
					due := !s.busy && time.Since(s.last) > adsRetry
					s.mu.Unlock()
					if due {
						_ = s.Update()
					}
				}
			}
		}
	}()
}

// ---------- the list ----------

func (s *SiteFilter) path() string { return filepath.Join(config.GetDBFolderPath(), s.dir) }

func (s *SiteFilter) readList() *SiteList {
	b, err := os.ReadFile(filepath.Join(s.path(), "list.json"))
	if err != nil {
		return nil
	}
	l := &SiteList{}
	if json.Unmarshal(b, l) != nil || l.Domains == 0 || !strings.HasPrefix(l.File, s.prefix) || l.File != filepath.Base(l.File) {
		return nil
	}
	return l
}

// Update fetches the newest list in the background.
func (s *SiteFilter) Update() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy {
		return nil
	}
	s.busy, s.err, s.last = true, "", time.Now()
	go func() {
		listWork <- struct{}{}
		defer func() { <-listWork }()
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		err := s.fetch(ctx)
		s.mu.Lock()
		s.busy = false
		if err != nil {
			s.err = err.Error()
			logger.Warning("the list of addresses was not updated: ", err)
		}
		s.mu.Unlock()
		if err == nil {
			s.changed()
		}
	}()
	return nil
}

func (s *SiteFilter) fetch(ctx context.Context) error {
	all := map[string]bool{}
	sources, own := s.from()
	for _, src := range sources {
		var got []string
		var err error
		for _, u := range src.urls {
			if got, err = fetchDomains(ctx, u); err == nil && len(got) < src.min {
				err = fmt.Errorf("%s has only %d addresses", hostOf(u), len(got))
			}
			if err == nil {
				break
			}
		}
		if err != nil {
			if src.min == 0 {
				logger.Info("a smaller list of addresses is left out: ", err)
				continue
			}
			return err
		}
		for _, d := range got {
			all[d] = true
		}
	}
	list := tidyDomains(all)
	sum := sha256.Sum256([]byte(strings.Join(list, "\n")))
	next := SiteList{Sum: hex.EncodeToString(sum[:]), Domains: len(list), At: time.Now().Unix()}
	now := s.readList()
	if now != nil {
		if len(list) < now.Domains/2 && !own {
			return fmt.Errorf("the new list has only %d addresses instead of %d; the old one stays", len(list), now.Domains)
		}
		if _, err := os.Stat(filepath.Join(s.path(), now.File)); err == nil && now.Sum == next.Sum {
			now.At = next.At
			return s.writeList(now)
		}
		next.Before = now.File
	}
	// a new name each time: the core keeps a file it knows in memory
	next.File = fmt.Sprintf("%s%d.dat", s.prefix, time.Now().UnixNano())
	b, err := adsFile(list)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.path(), 0o755); err != nil {
		return err
	}
	if err := writeWhole(filepath.Join(s.path(), next.File), b); err != nil {
		return err
	}
	if err := s.writeList(&next); err != nil {
		return err
	}
	logger.Infof("the list of addresses is new: %d", next.Domains)
	for _, dir := range []string{s.path(), config.GetBinFolderPath()} {
		old, _ := filepath.Glob(filepath.Join(dir, s.prefix+"*.dat*"))
		for _, f := range old {
			if n := filepath.Base(f); n != next.File && n != next.Before {
				os.Remove(f)
			}
		}
	}
	return nil
}

func (s *SiteFilter) writeList(l *SiteList) error {
	b, _ := json.Marshal(l)
	return writeWhole(filepath.Join(s.path(), "list.json"), b)
}

// writeWhole never leaves half a file behind.
func writeWhole(path string, b []byte) error {
	tmp := path + ".part"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func hostOf(u string) string {
	u = strings.TrimPrefix(u, "https://")
	host, _, _ := strings.Cut(u, "/")
	return host
}

func fetchDomains(ctx context.Context, url string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("no answer from %s", hostOf(url))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answers %s", hostOf(url), resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, adsMaxSize+1))
	if err != nil {
		return nil, fmt.Errorf("the download from %s stopped halfway", hostOf(url))
	}
	if len(b) > adsMaxSize {
		return nil, fmt.Errorf("the list from %s is too large", hostOf(url))
	}
	out, err := parseDomains(b)
	if err != nil {
		return nil, fmt.Errorf("the list from %s cannot be read: %w", hostOf(url), err)
	}
	return out, nil
}

// parseDomains reads plain lists of domains, hosts files and the simplest of
// the rules ad blockers in browsers use.
func parseDomains(b []byte) ([]string, error) {
	out := []string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l == "" || strings.ContainsAny(l[:1], "#![/@") {
			continue
		}
		l, _, _ = strings.Cut(l, " #")
		if f := strings.Fields(l); len(f) > 1 {
			if net.ParseIP(f[0]) == nil {
				continue
			}
			l = f[1]
		}
		l = strings.TrimPrefix(strings.TrimSuffix(strings.TrimPrefix(l, "||"), "^"), "*.")
		if l = strings.ToLower(strings.Trim(l, ".")); isDomain(l) {
			out = append(out, l)
		}
	}
	return out, sc.Err()
}

func isDomain(d string) bool {
	if len(d) > 253 || !strings.Contains(d, ".") || net.ParseIP(d) != nil {
		return false
	}
	for label := range strings.SplitSeq(d, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for i := range len(label) {
			if c := label[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}

// tidyDomains sorts, drops what a shorter entry covers already, and leaves out
// what must never be closed.
func tidyDomains(all map[string]bool) []string {
	for _, n := range adsNever {
		for d := n; d != ""; _, d, _ = strings.Cut(d, ".") {
			delete(all, d)
		}
	}
	out := make([]string, 0, len(all))
next:
	for d := range all {
		for _, up, ok := strings.Cut(d, "."); ok; _, up, ok = strings.Cut(up, ".") {
			if all[up] {
				continue next
			}
		}
		out = append(out, d)
	}
	slices.Sort(out)
	return out
}

// adsFile packs the domains the way the core reads them, and reads them back.
func adsFile(list []string) ([]byte, error) {
	site := &geodata.GeoSite{Code: strings.ToUpper(adsCode), Domain: make([]*geodata.Domain, len(list))}
	for i, d := range list {
		site.Domain[i] = &geodata.Domain{Type: geodata.Domain_Domain, Value: d}
	}
	b, err := proto.Marshal(&geodata.GeoSiteList{Entry: []*geodata.GeoSite{site}})
	if err != nil {
		return nil, err
	}
	back := &geodata.GeoSiteList{}
	if err := proto.Unmarshal(b, back); err != nil || len(back.Entry) != 1 || len(back.Entry[0].Domain) != len(list) || len(list) == 0 {
		return nil, errors.New("the list could not be packed")
	}
	return b, nil
}

// asset is the list's file where the core looks for it, or "". An update of
// the panel empties that folder; the list itself is kept beside the database.
func (s *SiteFilter) asset() string {
	l := s.readList()
	if l == nil {
		return ""
	}
	dst := filepath.Join(config.GetBinFolderPath(), l.File)
	src, err := os.Stat(filepath.Join(s.path(), l.File))
	if got, err2 := os.Stat(dst); err2 == nil && (err != nil || got.Size() == src.Size()) {
		return l.File
	}
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(s.path(), l.File))
	if err == nil {
		err = writeWhole(dst, b)
	}
	if err != nil {
		logger.Warning("the list of addresses is out of the core's reach: ", err)
		return ""
	}
	return l.File
}

// lost reports whether the list is known but its file is gone.
func (s *SiteFilter) lost() bool {
	l := s.readList()
	if l == nil {
		return false
	}
	_, err := os.Stat(filepath.Join(s.path(), l.File))
	_, err2 := os.Stat(filepath.Join(config.GetBinFolderPath(), l.File))
	return err != nil && err2 != nil
}

// ---------- in the core ----------

// rules closes the addresses on the list for those who have the filter; nil
// when nobody does. An error means that it is not known who does, or that the
// list is not there; that is no reason to open what is closed.
func (s *SiteFilter) rules() ([]any, error) {
	if on, err := s.settingService.getBool(s.on); err != nil || !on {
		return nil, err
	}
	all, err := s.settingService.getBool(s.all)
	if err != nil {
		return nil, err
	}
	file := s.asset()
	if file == "" {
		if s.readList() == nil {
			return nil, errNoList
		}
		return nil, fmt.Errorf("the file of the list %q is missing", strings.TrimSuffix(s.prefix, "-"))
	}
	var emails []string
	q := database.GetDB().Model(&xray.ClientTraffic{}).Joins("LEFT JOIN people ON people.id = client_traffics.person_id")
	if all {
		q = q.Where("people.id IS NULL OR people." + s.who(all))
	} else {
		q = q.Where("people." + s.who(all))
	}
	if err := q.Order("client_traffics.email").Pluck("client_traffics.email", &emails).Error; err != nil {
		return nil, err
	}
	if emails = slices.DeleteFunc(emails, func(e string) bool { return e == "" }); len(emails) == 0 {
		return nil, nil
	}
	rule := func(tag, match, to string) any {
		return map[string]any{"type": "field", "ruleTag": tag, "user": emails, "domain": []string{match}, "outboundTag": to}
	}
	out := []any{rule(strings.TrimSuffix(s.prefix, "-"), "ext:"+file+":"+adsCode, blockTag)}
	if s == AdultFilter {
		for _, e := range safeSearch {
			out = append(out, rule(e.tag, e.match, e.tag))
		}
	}
	return out, nil
}

// filterRules are the rules of all filters. One that cannot be made now stays
// as it is in running, the rules the core has.
func filterRules(running []any) []any {
	out := []any{}
	for _, s := range siteFilters {
		r, err := s.rules()
		if err != nil {
			for _, x := range running {
				if m, _ := x.(map[string]any); s.owns(m["ruleTag"]) {
					r = append(r, x)
				}
			}
			s.complain(err, len(r) > 0)
		}
		out = append(out, r...)
	}
	return out
}

// complain says once an hour what is wrong. A first list on its way is nothing to complain about.
func (s *SiteFilter) complain(err error, kept bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if errors.Is(err, errNoList) && !kept || time.Since(s.told) < time.Hour {
		return
	}
	s.told = time.Now()
	if kept {
		logger.Warning("site filters: the rules stay as they are: ", err)
	} else {
		logger.Warning("site filters: ", err)
	}
}

// owns tells the filter's rules from everybody else's.
func (s *SiteFilter) owns(tag any) bool {
	if tag == strings.TrimSuffix(s.prefix, "-") {
		return true
	}
	return s == AdultFilter && slices.ContainsFunc(safeSearch, func(e struct{ tag, to, match string }) bool { return tag == e.tag })
}

// isFilterRule tells such a rule in a config from the admin's.
func isFilterRule(tag any) bool {
	return slices.ContainsFunc(siteFilters, func(s *SiteFilter) bool { return s.owns(tag) })
}

// filterOutbounds is where those rules send connections. They are there as
// soon as a filter is on, so that its first client does not cost everybody a
// restart.
func filterOutbounds() []xray.OutboundConfig {
	out := []xray.OutboundConfig{}
	if AdFilter.On() || AdultFilter.On() {
		out = append(out, blockOutbound())
	}
	if AdultFilter.On() {
		for _, e := range safeSearch {
			out = append(out, xray.OutboundConfig{Protocol: "freedom", Tag: e.tag, Settings: json_util.RawMessage(`{"redirect":"` + e.to + `:0"}`)})
		}
	}
	return out
}

// withSniffing makes an inbound look at which site a connection is for, which
// is all there is to go by. Where the admin has that off, the answer is used
// for the routing rules alone and changes nothing else.
func withSniffing(raw string) string {
	m := map[string]any{}
	if strings.TrimSpace(raw) != "" && json.Unmarshal([]byte(raw), &m) != nil {
		return raw
	}
	if m == nil {
		m = map[string]any{}
	}
	on, _ := m["enabled"].(bool)
	meta, _ := m["metadataOnly"].(bool)
	have, _ := m["destOverride"].([]any)
	if !on {
		have = nil
	}
	changed := !on || meta
	if changed {
		m["enabled"], m["routeOnly"] = true, true
		delete(m, "metadataOnly")
	}
	for _, k := range []any{"http", "tls", "quic"} {
		if !slices.Contains(have, k) {
			have, changed = append(have, k), true
		}
	}
	if !changed {
		return raw
	}
	m["destOverride"] = have
	b, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return string(b)
}

// needsSniffing reports whether an inbound with clients does not look yet.
func needsSniffing() bool {
	var l []model.Inbound
	if database.GetDB().Where("enable = ?", true).Find(&l).Error != nil {
		return true
	}
	return slices.ContainsFunc(l, func(in model.Inbound) bool { return hasClients(&in) && withSniffing(in.Sniffing) != in.Sniffing })
}

func hasClients(in *model.Inbound) bool {
	settings := map[string]any{}
	return json.Unmarshal([]byte(in.Settings), &settings) == nil && multiUser(in, settings)
}
