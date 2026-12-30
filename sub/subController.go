package sub

import (
	"encoding/base64"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/alireza0/x-ui/web/service"

	"github.com/gin-gonic/gin"
)

type SUBController struct {
	subPath        string
	subJsonPath    string
	subEncrypt     bool
	updateInterval string
	look           Look

	subService     *SubService
	subJsonService *SubJsonService
	personService  service.PersonService
}

func NewSUBController(
	g *gin.RouterGroup,
	subPath string,
	jsonPath string,
	encrypt bool,
	showInfo bool,
	rModel string,
	update string,
	jsonMux string,
	jsonRules string,
	look Look,
) *SUBController {
	sub := NewSubService(showInfo, rModel)
	a := &SUBController{
		subPath:        subPath,
		subJsonPath:    jsonPath,
		subEncrypt:     encrypt,
		updateInterval: update,
		look:           look,

		subService:     sub,
		subJsonService: NewSubJsonService(jsonMux, jsonRules, sub),
	}
	a.initRouter(g)
	return a
}

func (a *SUBController) initRouter(g *gin.RouterGroup) {
	gLink := g.Group(a.subPath)
	gJson := g.Group(a.subJsonPath)

	gLink.GET(":subid", oneAtATime, a.subs)
	gLink.GET(":subid/:file", a.pageFile)
	gLink.POST(":subid/ads", a.setAds)

	gJson.GET(":subid", oneAtATime, a.subJsons)
}

func (a *SUBController) subs(c *gin.Context) {
	subId := c.Param("subid")
	host := c.Request.Host
	if colonIndex := strings.LastIndex(host, ":"); colonIndex != -1 {
		host, _, _ = net.SplitHostPort(c.Request.Host)
	}
	if c.GetHeader(service.CheckHeader) != "" {
		if v, ok := service.AnswerServeCheck(c.Request, host); ok {
			c.JSON(200, v)
			return
		}
	}
	subs, header, err := a.subService.GetSubs(subId, service.ShareHost(host))
	if err == nil && a.look.Page && wantsPage(c.Request) && a.page(c, subId, subs) {
		return
	}
	if err != nil || len(subs) == 0 {
		c.String(400, "Error!")
	} else {
		if text := a.checkDevice(c, subId); text != "" {
			// apps show this as the only server, and drop the ones they had
			subs = []string{"vless://00000000-0000-4000-8000-000000000000@127.0.0.1:1?type=tcp&security=none&encryption=none#" + url.PathEscape(text)}
		}
		result := ""
		for _, sub := range subs {
			result += sub + "\n"
		}

		// Add headers
		a.headers(c, subId, header)

		if c.Query("format") == "clash" || c.Query("format") == "" && clashApp.MatchString(c.Request.UserAgent()) {
			if text, n := clashProfile(subs, a.look.Title); n > 0 {
				c.Data(200, "application/yaml; charset=utf-8", []byte(text))
				return
			}
		}
		if a.subEncrypt {
			c.String(200, base64.StdEncoding.EncodeToString([]byte(result)))
		} else {
			c.String(200, result)
		}
	}
}

func (a *SUBController) subJsons(c *gin.Context) {
	subId := c.Param("subid")
	host := c.Request.Host
	if colonIndex := strings.LastIndex(host, ":"); colonIndex != -1 {
		host, _, _ = net.SplitHostPort(c.Request.Host)
	}
	jsonSub, header, err := a.subJsonService.GetJson(subId, service.ShareHost(host))
	if err != nil || len(jsonSub) == 0 {
		c.String(400, "Error!")
	} else if text := a.checkDevice(c, subId); text != "" {
		c.String(403, text)
	} else {

		// Add headers
		a.headers(c, subId, header)

		c.String(200, jsonSub)
	}
}

// headers tell the app about the subscription besides the configs.
func (a *SUBController) headers(c *gin.Context, subId, info string) {
	h := c.Writer.Header()
	h.Set("Subscription-Userinfo", info)
	h.Set("Profile-Update-Interval", a.updateInterval)
	h.Set("Profile-Title", a.title(subId))
	if v := safeLink(a.look.Support); v != "" {
		h.Set("Support-Url", v)
	}
	if a.look.Announce != "" {
		h.Set("Announce", headerText(a.look.Announce))
	}
	if a.look.Page {
		h.Set("Profile-Web-Page-Url", a.ownURL(c, subId, ""))
	}
}

// checkDevice records the device that asks and returns what to tell it when
// it may not have the configs. The headers are the ones Happ, v2RayTun,
// Hiddify and others exchange with panels.
func (a *SUBController) checkDevice(c *gin.Context, subId string) string {
	h := c.Request.Header
	// most apps use the first name of each, some have their own
	first := func(names ...string) string {
		for _, n := range names {
			if v := h.Get(n); v != "" {
				return v
			}
		}
		return ""
	}
	v := a.personService.CheckDevice(subId, service.DeviceRequest{
		HWID: first("X-Hwid", "X-Client-Hwid", "Hwid", "X-Device-Id"), OS: first("X-Device-Os", "X-Os"), OSVersion: first("X-Ver-Os", "X-Os-Version", "X-Device-Os-Version"),
		Model: first("X-Device-Model", "X-Model", "Device-Model", "X-Device-Name"), Client: h.Get("X-Client"), AppVersion: h.Get("X-App-Version"), UserAgent: c.Request.UserAgent(), IP: requestIP(c),
	})
	out := c.Writer.Header()
	if v.Limit > 0 || v.Blocked {
		out.Set("X-Hwid-Active", "true")
	}
	switch {
	case v.Blocked:
		return "⛔ این دستگاه مسدود است | This device is blocked"
	case v.NeedsDevice:
		out.Set("X-Hwid-Not-Supported", "true")
		return "⛔ با برنامه‌ی Happ یا v2RayTun وارد شوید | Use Happ or v2RayTun"
	case v.Full:
		out.Set("X-Hwid-Max-Devices-Reached", "true")
		out.Set("X-Hwid-Limit", "true")
		return "⛔ سقف " + strconv.Itoa(v.Limit) + " دستگاه پر شده | Device limit reached"
	}
	return ""
}

// requestIP trusts a forwarded address only from a proxy on this server.
func requestIP(c *gin.Context) string {
	host, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	if err != nil {
		host = c.Request.RemoteAddr
	}
	if real := service.RealAddr(host); real != host {
		return real // came in over one of our tunnels; such a client may write what it likes in headers
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		list := strings.Split(c.GetHeader("X-Forwarded-For"), ",")
		if last := strings.TrimSpace(list[len(list)-1]); net.ParseIP(last) != nil {
			return last
		}
	}
	return host
}
