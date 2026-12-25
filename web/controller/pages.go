package controller

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// PageInfo is one page of the panel: where it lives below the panel's path, its
// template and its title.
type PageInfo struct{ Path, File, Title string }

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
	pages   map[string]*Page  // language + " " + path
	version map[string]string // by language
}

// stands in for the version while the pages it is made from are rendered
const versionMark = "SHABAHPAGESVERSION"

// NewPageSet renders all pages. render writes one with the given values.
func NewPageSet(langs []string, basePath string, values gin.H, render func(lang string, p PageInfo, values gin.H) ([]byte, error), pack func([]byte) []byte) (*PageSet, error) {
	s := &PageSet{pages: map[string]*Page{}, version: map[string]string{}}
	for _, lang := range langs {
		done := make([][]byte, len(PageList))
		all := sha256.New()
		for i, p := range PageList {
			v := gin.H{"title": p.Title, "request_uri": basePath + p.Path, "base_path": basePath, "lang": lang, "pages_ver": versionMark}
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
		s.version[lang] = version
		for i, p := range PageList {
			b := bytes.ReplaceAll(done[i], []byte(versionMark), []byte(version))
			sum := sha256.Sum256(b)
			s.pages[lang+" "+p.Path] = &Page{etag: `"` + hex.EncodeToString(sum[:8]) + `"`, plain: b, gz: pack(b)}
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
	set, lang := pagesOf(c), c.GetString("lang")
	var page *Page
	if set != nil {
		page = set.pages[lang+" "+p.Path]
	}
	if page == nil { // development: templates are read anew for every request
		html(c, p.File, p.Title, nil)
		return
	}
	h := c.Writer.Header()
	h.Set("Vary", "Accept-Encoding, Cookie")
	h.Set("ETag", page.etag)
	if v := c.Query("v"); v != "" && v == set.version[lang] && p.Path != "" {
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
		c.Header("X-Pages", set.version[c.GetString("lang")])
	}
}
