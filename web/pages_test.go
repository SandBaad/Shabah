package web

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alireza0/x-ui/web/controller"
	"github.com/alireza0/x-ui/web/locale"

	"github.com/gin-gonic/gin"
)

func TestPagesCanBeKept(t *testing.T) {
	if err := locale.InitLocalizer(i18nFS, stubSettingService{}); err != nil {
		t.Fatal(err)
	}
	set, err := (&Server{}).renderPages("/p/", gin.H{"asset_ver": "abc", "iplimitSupported": "true"})
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.ReleaseMode)
	e := gin.New()
	e.Use(func(c *gin.Context) { c.Set("pages", set) }, locale.LocalizerMiddleware())
	for _, p := range controller.PageList {
		e.GET("/p/"+p.Path, func(c *gin.Context) { controller.ServePage(c, p) })
		if !set.Has(p.Path) {
			t.Error(p.Path)
		}
	}
	if set.Has("xui/inbound/list") || (*controller.PageSet)(nil).Has("xui/") {
		t.Error("not a page")
	}
	get := func(path, lang string, more ...string) *http.Response {
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: "lang", Value: lang})
		for i := 0; i < len(more); i += 2 {
			r.Header.Set(more[i], more[i+1])
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		return w.Result()
	}
	text := func(r *http.Response) string { b, _ := io.ReadAll(r.Body); return string(b) }

	en, fa := get("/p/xui/inbounds", "en-US"), get("/p/xui/inbounds", "fa-IR")
	enText, faText := text(en), text(fa)
	if !strings.Contains(enText, `lang="en-US"`) || !strings.Contains(faText, `lang="fa-IR"`) || !strings.Contains(faText, "ورودی") || en.Header.Get("ETag") == fa.Header.Get("ETag") {
		t.Fatal("each language needs its own page")
	}
	if en.Header.Get("Cache-Control") != "private, no-cache" || strings.Contains(enText, "SHABAHPAGESVERSION") {
		t.Fatal(en.Header)
	}
	_, rest, _ := strings.Cut(enText, `/p/xui/inbounds?v=`)
	v, _, _ := strings.Cut(rest, `"`)
	if len(v) != 12 {
		t.Fatalf("no version in the menu: %.30q", rest)
	}
	if c := get("/p/xui/inbounds?v="+v, "en-US").Header.Get("Cache-Control"); !strings.Contains(c, "max-age") {
		t.Error("the page of this version may be kept:", c)
	}
	for _, x := range []*http.Response{get("/p/xui/inbounds?v="+v, "fa-IR"), get("/p/xui/inbounds?v=old", "en-US"), get("/p/", "en-US"), get("/p/?v="+v, "en-US")} {
		if c := x.Header.Get("Cache-Control"); c != "private, no-cache" {
			t.Error("must ask again:", c)
		}
	}
	if r := get("/p/xui/inbounds", "en-US", "If-None-Match", "W/"+en.Header.Get("ETag")); r.StatusCode != 304 || text(r) != "" {
		t.Error("unchanged page sent again", r.StatusCode)
	}
	z := get("/p/xui/inbounds", "en-US", "Accept-Encoding", "gzip, deflate")
	gz, err := gzip.NewReader(z.Body)
	if err != nil || z.Header.Get("Content-Encoding") != "gzip" {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(gz); string(b) != enText {
		t.Error("the compressed page differs")
	}
}
