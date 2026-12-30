package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/alireza0/x-ui/config"
)

// ---------------------------------------------------------------------------
// Where the lists come from. Projects move and end, so the owner can put other
// addresses in place of the ones that came with the panel, or more beside them.
// ---------------------------------------------------------------------------

// ListLink is one address a list is made of.
type ListLink struct {
	URL string `json:"url"`
	Own bool   `json:"own,omitempty"` // put in by the owner
}

const listLinksMax = 20

var errListLink = errors.New("listLink")

// ownLinks are the addresses that were changed, by list.
func ownLinks() map[string][]string {
	out := map[string][]string{}
	v, _ := (&SettingService{}).getString("listLinks")
	_ = json.Unmarshal([]byte(v), &out)
	return out
}

func filterOf(key string) *SiteFilter {
	i := slices.IndexFunc(siteFilters, func(f *SiteFilter) bool { return f.column == key })
	if i < 0 {
		return nil
	}
	return siteFilters[i]
}

func coreListOf(key string) *CoreList {
	i := slices.IndexFunc(coreLists, func(l *CoreList) bool { return l.Key == key })
	if i < 0 {
		return nil
	}
	return coreLists[i]
}

// defaultLinks are the ones that came with the panel. Each has another place
// where the same can be had, which is tried by itself.
func defaultLinks(key string) (out []string) {
	if f := filterOf(key); f != nil {
		for _, s := range f.sources {
			out = append(out, s.urls[0])
		}
	} else if l := coreListOf(key); l != nil {
		for i := range l.files {
			out = append(out, l.files[i].urls()[0])
		}
	}
	return out
}

func linksOf(key string) []ListLink {
	def := defaultLinks(key)
	use := ownLinks()[key]
	if len(use) == 0 {
		use = def
	}
	out := []ListLink{}
	for _, u := range use {
		out = append(out, ListLink{URL: u, Own: !slices.Contains(def, u)})
	}
	return out
}

func validLink(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && len(s) < 1000
}

// SetListLinks keeps the addresses of a list and fetches it anew. None at all,
// or the ones that came with the panel, is the way back.
func SetListLinks(key string, links []string) error {
	def := defaultLinks(key)
	if def == nil {
		return errors.New("unknown list")
	}
	use := []string{}
	for _, l := range links {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		if !validLink(l) {
			return errListLink
		}
		if coreListOf(key) != nil || !slices.Contains(use, l) {
			use = append(use, l)
		}
	}
	if len(use) > listLinksMax || coreListOf(key) != nil && len(use) != 0 && len(use) != len(def) {
		return errListLink
	}
	all := ownLinks()
	if delete(all, key); len(use) > 0 && !slices.Equal(use, def) {
		all[key] = use
	}
	v := ""
	if len(all) > 0 {
		b, _ := json.Marshal(all)
		v = string(b)
	}
	if err := (&SettingService{}).setString("listLinks", v); err != nil {
		return err
	}
	if f := filterOf(key); f != nil && !f.On() {
		return nil // fetched when it is switched on
	}
	return UpdateLists(key)
}

// CheckListLink tells how much of a list is at an address.
func CheckListLink(ctx context.Context, key, link string) (int, error) {
	if !validLink(link) {
		return 0, errListLink
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if filterOf(key) != nil {
		got, err := fetchDomains(ctx, link)
		if err == nil && len(got) == 0 {
			err = errors.New("no addresses in it")
		}
		return len(got), err
	}
	part := filepath.Join(config.GetBinFolderPath(), pinPrefix+"check.part")
	defer os.Remove(part)
	select {
	case listWork <- struct{}{}:
		defer func() { <-listWork }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	if err := fetchFile(ctx, link, part); err != nil {
		return 0, err
	}
	codes, err := scanFile(part)
	if err == nil && countOf(codes) == 0 {
		err = errors.New("no lists in it")
	}
	return countOf(codes), err
}

func scanFile(path string) ([]listCode, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return scanCodes(b)
}

// from are the sources of a filter as they are set now.
func (s *SiteFilter) from() (out []adSource, own bool) {
	for _, l := range linksOf(s.column) {
		if i := slices.IndexFunc(s.sources, func(d adSource) bool { return d.urls[0] == l.URL }); i >= 0 {
			out = append(out, s.sources[i])
			continue
		}
		own = true
		out = append(out, adSource{urls: []string{l.URL}, min: 1})
	}
	return out, own || len(out) != len(s.sources)
}

// where is one core file's address, and whether the owner chose it.
func (l *CoreList) where(i int) ([]string, bool) {
	if links := linksOf(l.Key); i < len(links) && links[i].Own {
		return []string{links[i].URL}, true
	}
	return l.files[i].urls(), false
}

// takeLinks follows the main panel, which decides for its servers.
func takeLinks(v *string) {
	set := &SettingService{}
	if v == nil {
		return
	}
	if have, _ := set.getString("listLinks"); have != *v {
		_ = set.setString("listLinks", *v)
	}
}

func listLinksNow() *string {
	v, _ := (&SettingService{}).getString("listLinks")
	return &v
}
