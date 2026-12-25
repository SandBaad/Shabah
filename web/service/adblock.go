package service

// Ad blocking. A client turns it on, and the core closes their connections to
// advertising and tracking addresses. Nothing is installed on the phone.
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
	"github.com/alireza0/x-ui/xray"

	"github.com/xtls/xray-core/common/geodata"
	"google.golang.org/protobuf/proto"
)

// AdBlockService decides whose connections are cleaned and keeps the list new.
type AdBlockService struct {
	settingService SettingService
}

const (
	adsPrefix  = "shabah-ads-"
	adsCode    = "ads"
	adsRuleTag = "shabah-ads"
	adsRetry   = 10 * time.Minute // after a first download that failed
	adsMaxSize = 40 << 20
)

type adSource struct {
	urls []string // the same list, wherever it can be had
	min  int      // fewer addresses than this is not the list; 0: it may be missing
}

// overridden by tests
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

// AdList is the list in use.
type AdList struct {
	File    string `json:"file"`
	Before  string `json:"before"` // the one it replaced; the core may still hold it
	Sum     string `json:"sum"`
	Domains int    `json:"domains"`
	At      int64  `json:"at"` // when it was last asked for
}

// AdBlockState is what the Clients page shows.
type AdBlockState struct {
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

	adsMu   sync.Mutex
	adsBusy bool
	adsErr  string
	adsLast time.Time // the last download that began
	adsKick = make(chan struct{}, 1)

	adsChoice sync.Map // subscription id -> when its owner last pressed the button
)

func (s *AdBlockService) On() bool {
	on, err := s.settingService.getBool("adBlock")
	return err == nil && on
}

// All reports whether everybody has it who did not turn it off.
func (s *AdBlockService) All() bool {
	all, err := s.settingService.getBool("adBlockAll")
	return err == nil && all
}

// For reports whether a client's connections are cleaned.
func (s *AdBlockService) For(p *model.Person) bool {
	return s.On() && (p.Ads > 0 || p.Ads == 0 && s.All())
}

func (s *AdBlockService) State() AdBlockState {
	st := AdBlockState{On: s.On(), All: s.All()}
	if l := readAdList(); l != nil {
		st.Domains, st.At = l.Domains, l.At
	}
	adsMu.Lock()
	st.Busy, st.Error = adsBusy, adsErr
	adsMu.Unlock()
	db := database.GetDB()
	var n, of int64
	db.Model(&model.Person{}).Count(&of)
	db.Model(&model.Person{}).Where(wantsAds(st.All)).Count(&n)
	st.Clients, st.Of = int(n), int(of)
	return st
}

func wantsAds(all bool) string {
	if all {
		return "ads >= 0"
	}
	return "ads > 0"
}

// Save switches it for the whole panel. The first time, the list is fetched.
func (s *AdBlockService) Save(on, all bool) error {
	was := s.On()
	if err := s.settingService.setBool("adBlockAll", all); err != nil {
		return err
	}
	if err := s.settingService.setBool("adBlock", on); err != nil {
		return err
	}
	if on && !was && s.needsSniffing() {
		// only a restart changes how a running inbound looks at connections
		isNeedXrayRestart.Store(true)
	}
	if on && readAdList() == nil {
		return s.Update()
	}
	s.changed()
	return nil
}

// Choose is the button of one client.
func (s *AdBlockService) Choose(id int, on bool) error {
	v := -1
	if on {
		v = 1
	}
	res := database.GetDB().Model(&model.Person{}).Where("id = ?", id).Update("ads", v)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrPersonUnknown
	}
	s.changed()
	return nil
}

// ChooseBySub is the same button on the client's own page.
func (s *AdBlockService) ChooseBySub(subID string, on bool) error {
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
	return s.Choose(p.Id, on)
}

// changed lets the core know soon, several changes at once.
func (s *AdBlockService) changed() {
	select {
	case adsKick <- struct{}{}:
	default:
	}
}

// StartAdBlock keeps the running core in step with who wants it, also when
// clients come, go or get new configs elsewhere in the panel.
func StartAdBlock(ctx context.Context) {
	s := &AdBlockService{}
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
			if err := (&XrayService{}).applyAds(); err != nil {
				logger.Warning("ad blocking: ", err)
			}
			if s.On() && readAdList() == nil {
				adsMu.Lock()
				due := !adsBusy && time.Since(adsLast) > adsRetry
				adsMu.Unlock()
				if due {
					_ = s.Update()
				}
			}
		}
	}()
}

// ---------- the list ----------

func adsDir() string { return filepath.Join(config.GetDBFolderPath(), "adblock") }

func readAdList() *AdList {
	b, err := os.ReadFile(filepath.Join(adsDir(), "list.json"))
	if err != nil {
		return nil
	}
	l := &AdList{}
	if json.Unmarshal(b, l) != nil || l.Domains == 0 || !strings.HasPrefix(l.File, adsPrefix) || l.File != filepath.Base(l.File) {
		return nil
	}
	return l
}

// Update fetches the newest list in the background.
func (s *AdBlockService) Update() error {
	adsMu.Lock()
	defer adsMu.Unlock()
	if adsBusy {
		return nil
	}
	adsBusy, adsErr, adsLast = true, "", time.Now()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		err := s.fetch(ctx)
		adsMu.Lock()
		adsBusy = false
		if err != nil {
			adsErr = err.Error()
			logger.Warning("the list of ad addresses was not updated: ", err)
		}
		adsMu.Unlock()
		if err == nil {
			s.changed()
		}
	}()
	return nil
}

func (s *AdBlockService) fetch(ctx context.Context) error {
	all := map[string]bool{}
	for _, src := range adSources {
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
				logger.Info("a smaller list of ad addresses is left out: ", err)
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
	next := AdList{Sum: hex.EncodeToString(sum[:]), Domains: len(list), At: time.Now().Unix()}
	now := readAdList()
	if now != nil {
		if len(list) < now.Domains/2 {
			return fmt.Errorf("the new list has only %d addresses instead of %d; the old one stays", len(list), now.Domains)
		}
		if _, err := os.Stat(filepath.Join(adsDir(), now.File)); err == nil && now.Sum == next.Sum {
			now.At = next.At
			return writeAdList(now)
		}
		next.Before = now.File
	}
	// a new name each time: the core keeps a file it knows in memory
	next.File = fmt.Sprintf("%s%d.dat", adsPrefix, time.Now().UnixNano())
	b, err := adsFile(list)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(adsDir(), 0o755); err != nil {
		return err
	}
	if err := writeWhole(filepath.Join(adsDir(), next.File), b); err != nil {
		return err
	}
	if err := writeAdList(&next); err != nil {
		return err
	}
	logger.Infof("the list of ad addresses is new: %d", next.Domains)
	for _, dir := range []string{adsDir(), config.GetBinFolderPath()} {
		old, _ := filepath.Glob(filepath.Join(dir, adsPrefix+"*.dat*"))
		for _, f := range old {
			if n := filepath.Base(f); n != next.File && n != next.Before {
				os.Remove(f)
			}
		}
	}
	return nil
}

func writeAdList(l *AdList) error {
	b, _ := json.Marshal(l)
	return writeWhole(filepath.Join(adsDir(), "list.json"), b)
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
	b, err := io.ReadAll(io.LimitReader(resp.Body, adsMaxSize))
	if err != nil {
		return nil, fmt.Errorf("the download from %s stopped halfway", hostOf(url))
	}
	return parseDomains(b), nil
}

// parseDomains reads plain lists of domains, hosts files and the simplest of
// the rules ad blockers in browsers use.
func parseDomains(b []byte) []string {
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
	return out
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

// adsAsset is the list's file where the core looks for it, or "". An update of
// the panel empties that folder; the list itself is kept beside the database.
func adsAsset() string {
	l := readAdList()
	if l == nil {
		return ""
	}
	dst := filepath.Join(config.GetBinFolderPath(), l.File)
	src, err := os.Stat(filepath.Join(adsDir(), l.File))
	if got, err2 := os.Stat(dst); err2 == nil && (err != nil || got.Size() == src.Size()) {
		return l.File
	}
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(adsDir(), l.File))
	if err == nil {
		err = writeWhole(dst, b)
	}
	if err != nil {
		logger.Warning("the list of ad addresses is out of the core's reach: ", err)
		return ""
	}
	return l.File
}

// ---------- in the core ----------

// rule closes ad addresses for those who want it; nil when nobody does.
func (s *AdBlockService) rule() map[string]any {
	if !s.On() {
		return nil
	}
	file := adsAsset()
	if file == "" {
		return nil
	}
	all := s.All()
	var emails []string
	q := database.GetDB().Model(&xray.ClientTraffic{}).Joins("LEFT JOIN people ON people.id = client_traffics.person_id")
	if all {
		q = q.Where("people.id IS NULL OR people." + wantsAds(all))
	} else {
		q = q.Where("people." + wantsAds(all))
	}
	if err := q.Order("client_traffics.email").Pluck("client_traffics.email", &emails).Error; err != nil {
		logger.Warning("ad blocking: ", err)
		return nil
	}
	if emails = slices.DeleteFunc(emails, func(e string) bool { return e == "" }); len(emails) == 0 {
		return nil
	}
	return map[string]any{"type": "field", "ruleTag": adsRuleTag, "user": emails, "domain": []string{"ext:" + file + ":" + adsCode}, "outboundTag": blockTag}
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
func (s *AdBlockService) needsSniffing() bool {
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
