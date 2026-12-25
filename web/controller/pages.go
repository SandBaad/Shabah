package controller

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"

	"github.com/alireza0/x-ui/web/service"

	"github.com/gin-gonic/gin"
)

// PageInfo is one page of the panel: where it lives below the panel's path, its
// template and its title.
type PageInfo struct{ Path, File, Title string }

// slimMark goes before the language of the pages an entry server shows.
const slimMark = "slim "

// pagesFor is the set of pages this panel shows now.
func pagesFor(c *gin.Context) string {
	if service.PanelSlim() {
		return slimMark + c.GetString("lang")
	}
	return c.GetString("lang")
}

var PageList = []PageInfo{
	{"", "login.html", "pages.login.title"},
	{"xui/", "index.html", "pages.index.title"},
	{"xui/clients", "clients.html", "sb.clientsTitle"},
	{"xui/inbounds", "inbounds.html", "pages.inbounds.title"},
	{"xui/outbounds", "outbounds.html", "pages.outbounds.title"},
	{"xui/routing", "routing_rules.html", "pages.routingRules.title"},
	{"xui/xray", "xray.html", "pages.xray.title"},
	{"xui/nodes", "nodes.html", "pages.nodes.title"},
	{"xui/reach", "reach.html", "sb.reach"},
	{"xui/api", "api_docs.html", "pages.apiDocs.title"},
	{"xui/settings", "settings.html", "pages.settings.title"},
}

// Page is a finished page. It holds texts and forms only, nothing that belongs
// to one login or one request: the values come afterwards.
type Page struct {
	etag      string
	plain, gz []byte
}

// PageSet holds every page in every language, ready to be sent. Browsers may
// keep pages asked for under the set's version, so changing between tabs does
// not have to wait for the network.
type PageSet struct {
	pages   map[string]*Page  // set + " " + path
	version map[string]string // by set: a language, for entry servers with slimMark
}

// stands in for the version while the pages it is made from are rendered
const versionMark = "SHABAHPAGESVERSION"

// NewPageSet renders all pages. render writes one with the given values.
func NewPageSet(langs []string, basePath string, values gin.H, render func(lang string, p PageInfo, values gin.H) ([]byte, error), pack func([]byte) []byte) (*PageSet, error) {
	s := &PageSet{pages: map[string]*Page{}, version: map[string]string{}}
	sets := []string{}
	for _, lang := range langs {
		sets = append(sets, lang, slimMark+lang)
	}
	for _, set := range sets {
		lang, slim := strings.CutPrefix(set, slimMark)
		list := PageList
		if slim {
			list = slices.DeleteFunc(slices.Clone(PageList), func(p PageInfo) bool {
				sub, ok := strings.CutPrefix(p.Path, "xui/")
				return ok && (service.SlimHides(sub) || sub == "api" || sub == "nodes")
			})
			for i := range list {
				if list[i].Path == "xui/" {
					list[i].File = "server.html"
				}
			}
		}
		done := make([][]byte, len(list))
		all := sha256.New()
		for i, p := range list {
			v := gin.H{"slim": slim, "title": p.Title, "request_uri": basePath + p.Path, "base_path": basePath, "lang": lang, "pages_ver": versionMark}
			for k, x := range values {
				v[k] = x
			}
			b, err := render(lang, p, getContext(v))
			if err != nil {
				return nil, err
			}
			done[i] = b
			all.Write(b)
		}
		version := hex.EncodeToString(all.Sum(nil)[:6])
		s.version[set] = version
		for i, p := range list {
			b := bytes.ReplaceAll(done[i], []byte(versionMark), []byte(version))
			sum := sha256.Sum256(b)
			s.pages[set+" "+p.Path] = &Page{etag: `"` + hex.EncodeToString(sum[:8]) + `"`, plain: b, gz: pack(b)}
		}
	}
	return s, nil
}

// Has reports whether a path below the panel's path is one of the pages.
func (s *PageSet) Has(path string) bool {
	for _, p := range PageList {
		if p.Path == path {
			return s != nil
		}
	}
	return false
}

func pagesOf(c *gin.Context) *PageSet {
	s, _ := c.Get("pages")
	set, _ := s.(*PageSet)
	return set
}

// ServePage sends a page of the panel.
func ServePage(c *gin.Context, p PageInfo) {
	set, which := pagesOf(c), pagesFor(c)
	var page *Page
	if set != nil {
		page = set.pages[which+" "+p.Path]
	}
	if page == nil && set != nil { // an entry server has no such page
		c.Redirect(http.StatusFound, c.GetString("base_path")+"xui/")
		return
	}
	if page == nil { // development: templates are read anew for every request
		html(c, p.File, p.Title, nil)
		return
	}
	h := c.Writer.Header()
	h.Set("Vary", "Accept-Encoding, Cookie")
	h.Set("ETag", page.etag)
	if v := c.Query("v"); v != "" && v == set.version[which] && p.Path != "" {
		// any change of the pages changes the address too
		h.Set("Vary", "Accept-Encoding")
		h.Set("Cache-Control", "private, max-age=2592000")
	} else {
		h.Set("Cache-Control", "private, no-cache")
	}
	if strings.Contains(c.GetHeader("If-None-Match"), page.etag) {
		c.Status(http.StatusNotModified)
		c.Writer.WriteHeaderNow()
		return
	}
	body := page.plain
	if page.gz != nil && strings.Contains(c.GetHeader("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		body = page.gz
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", body)
}

// tellVersion lets a page the browser kept find out that it is out of date.
func tellVersion(c *gin.Context) {
	if set := pagesOf(c); set != nil && isAjax(c) {
		c.Header("X-Pages", set.version[pagesFor(c)])
	}
}
