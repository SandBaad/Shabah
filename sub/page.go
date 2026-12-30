package sub

import (
	_ "embed"
	"encoding/base64"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/alireza0/x-ui/web"
	"github.com/alireza0/x-ui/web/service"

	"github.com/gin-gonic/gin"
	"github.com/goccy/go-json"
)

//go:embed page.html
var pageHTML string

var pageTemplate = template.Must(template.New("page").Parse(pageHTML))

type pageLink struct {
	Name string `json:"name"`
	Link string `json:"link"`
}

type pageData struct {
	Name       string     `json:"name"`
	Title      string     `json:"title"`
	Up         int64      `json:"up"`
	Down       int64      `json:"down"`
	Total      int64      `json:"total"`
	Expiry     int64      `json:"expiry"` // ms; negative: that long after first use
	Enable     bool       `json:"enable"`
	Active     bool       `json:"active"`
	LastOnline int64      `json:"lastOnline"`
	Updates    string     `json:"updates"`
	Support    string     `json:"support"`
	Announce   string     `json:"announce"`
	URL        string     `json:"url"`
	Links      []pageLink `json:"links"`
	// ad blocking: nil when the panel does not offer it
	Ads *bool `json:"ads"`
}

// wantsPage tells a person with a browser from an app that fetches configs.
func wantsPage(r *http.Request) bool {
	return r.URL.Query().Get("format") == "" && strings.HasPrefix(r.UserAgent(), "Mozilla/") && strings.Contains(r.Header.Get("Accept"), "text/html")
}

// page shows a person their own subscription: what is left, and how to add it.
func (a *SUBController) page(c *gin.Context, subId string, links []string) bool {
	p, err := a.personService.BySub(subId)
	if err != nil || p == nil {
		return false
	}
	d := pageData{Name: p.Name, Title: a.look.Title, Up: p.Up, Down: p.Down, Total: p.Total, Expiry: p.ExpiryTime, Enable: p.Enable, Active: p.Active,
		LastOnline: p.LastOnline, Updates: a.updateInterval, Support: safeLink(a.look.Support), Announce: a.look.Announce, URL: a.ownURL(c, subId, p.Name), Links: []pageLink{}}
	if service.AdFilter.On() {
		on := service.AdFilter.For(&p.Person)
		d.Ads = &on
	}
	// with a limit on devices single configs would be a way around it
	if p.DeviceLimit <= 0 {
		for _, l := range links {
			d.Links = append(d.Links, pageLink{linkName(l), l})
		}
	}
	qr, err := web.Asset("qrcode/qrious.min.js")
	if err != nil {
		return false
	}
	b, err := json.Marshal(d) // escapes < and > for the script it is put in
	if err != nil {
		return false
	}
	h := c.Writer.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer") // the address is the key to the configs
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	title := d.Title
	if title == "" {
		title = d.Name
	}
	c.Status(http.StatusOK)
	_ = pageTemplate.Execute(c.Writer, map[string]any{"title": title, "data": template.JS(b), "qr": template.JS(qr), "files": strings.TrimSuffix(c.Request.URL.Path, "/")})
	return true
}

// setAds is the page's switch for ad blocking.
func (a *SUBController) setAds(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !a.look.Page {
		c.Status(http.StatusNotFound)
		return
	}
	on := c.PostForm("on") == "true"
	switch err := service.AdFilter.ChooseBySub(c.Param("subid"), on); err {
	case nil:
		c.JSON(http.StatusOK, gin.H{"on": on})
	case service.ErrAdsTooSoon:
		c.Status(http.StatusTooManyRequests)
	default:
		c.Status(http.StatusNotFound)
	}
}

// pageFile serves the page's fonts; the page asks for nothing else.
func (a *SUBController) pageFile(c *gin.Context) {
	name := c.Param("file")
	if name != "geist.woff2" && name != "vazirmatn.woff2" {
		c.Status(http.StatusNotFound)
		return
	}
	b, err := web.Asset("fonts/" + name)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "public, max-age=604800")
	c.Data(http.StatusOK, "font/woff2", b)
}

// ownURL is the subscription's address: the one the admin set for a proxy, or
// the one it was opened with.
func (a *SUBController) ownURL(c *gin.Context, subId, name string) string {
	tail := url.PathEscape(subId)
	if name != "" {
		tail += "?name=" + url.QueryEscape(name)
	}
	if a.look.URI != "" {
		return a.look.URI + tail
	}
	scheme := "http://"
	if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
		scheme = "https://"
	}
	return scheme + c.Request.Host + a.subPath + tail
}

func safeLink(v string) string {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "@") && len(v) > 1 {
		return "https://t.me/" + url.PathEscape(v[1:])
	}
	for _, s := range []string{"https://", "http://", "tg://", "mailto:"} {
		if strings.HasPrefix(strings.ToLower(v), s) {
			return v
		}
	}
	return ""
}

func linkName(link string) string {
	if rest, ok := strings.CutPrefix(link, "vmess://"); ok {
		var v struct {
			PS string `json:"ps"`
		}
		if b, err := base64.StdEncoding.DecodeString(rest); err == nil && json.Unmarshal(b, &v) == nil && v.PS != "" {
			return v.PS
		}
		return "VMess"
	}
	if _, frag, ok := strings.Cut(link, "#"); ok {
		if name, err := url.PathUnescape(frag); err == nil && name != "" {
			return name
		}
	}
	scheme, _, _ := strings.Cut(link, "://")
	return strings.ToUpper(scheme)
}

// title is what apps call the subscription: the admin's title, or the name.
func (a *SUBController) title(subId string) string {
	t := a.look.Title
	if t == "" {
		if t = a.personService.NameOf(subId); t == "" {
			t = subId
			if p, err := a.personService.BySub(subId); err == nil && p != nil { // the API made them, nobody looked yet
				t = p.Name
			}
		}
	}
	return headerText(t)
}

// headerText keeps plain text as it is; apps read anything else as base64.
func headerText(v string) string {
	for _, r := range v {
		if r < 32 || r > 126 {
			return "base64:" + base64.StdEncoding.EncodeToString([]byte(v))
		}
	}
	return v
}

// Look is what the admin wrote for the people who use subscriptions.
type Look struct {
	Page                          bool
	Title, Support, Announce, URI string
}

func loadLook(s *service.SettingService) Look {
	l := Look{}
	l.Page, _ = s.GetSubPage()
	l.Title, _ = s.GetSubTitle()
	l.Support, _ = s.GetSubSupport()
	l.Announce, _ = s.GetSubAnnounce()
	l.URI, _ = s.GetSubURI()
	return l
}
