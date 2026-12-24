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
) *SUBController {
	sub := NewSubService(showInfo, rModel)
	a := &SUBController{
		subPath:        subPath,
		subJsonPath:    jsonPath,
		subEncrypt:     encrypt,
		updateInterval: update,

		subService:     sub,
		subJsonService: NewSubJsonService(jsonMux, jsonRules, sub),
	}
	a.initRouter(g)
	return a
}

func (a *SUBController) initRouter(g *gin.RouterGroup) {
	gLink := g.Group(a.subPath)
	gJson := g.Group(a.subJsonPath)

	gLink.GET(":subid", a.subs)

	gJson.GET(":subid", a.subJsons)
}

func (a *SUBController) subs(c *gin.Context) {
	subId := c.Param("subid")
	host := c.Request.Host
	if colonIndex := strings.LastIndex(host, ":"); colonIndex != -1 {
		host, _, _ = net.SplitHostPort(c.Request.Host)
	}
	subs, header, err := a.subService.GetSubs(subId, host)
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
		c.Writer.Header().Set("Subscription-Userinfo", header)
		c.Writer.Header().Set("Profile-Update-Interval", a.updateInterval)
		c.Writer.Header().Set("Profile-Title", subId)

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
	jsonSub, header, err := a.subJsonService.GetJson(subId, host)
	if err != nil || len(jsonSub) == 0 {
		c.String(400, "Error!")
	} else if text := a.checkDevice(c, subId); text != "" {
		c.String(403, text)
	} else {

		// Add headers
		c.Writer.Header().Set("Subscription-Userinfo", header)
		c.Writer.Header().Set("Profile-Update-Interval", a.updateInterval)
		c.Writer.Header().Set("Profile-Title", subId)

		c.String(200, jsonSub)
	}
}

// checkDevice records the device that asks and returns what to tell it when
// it may not have the configs. The headers are the ones Happ, v2RayTun,
// Hiddify and others exchange with panels.
func (a *SUBController) checkDevice(c *gin.Context, subId string) string {
	h := c.Request.Header
	v := a.personService.CheckDevice(subId, service.DeviceRequest{
		HWID: h.Get("X-Hwid"), OS: h.Get("X-Device-Os"), OSVersion: h.Get("X-Ver-Os"), Model: h.Get("X-Device-Model"),
		AppVersion: h.Get("X-App-Version"), UserAgent: c.Request.UserAgent(), IP: requestIP(c),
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
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		list := strings.Split(c.GetHeader("X-Forwarded-For"), ",")
		if last := strings.TrimSpace(list[len(list)-1]); net.ParseIP(last) != nil {
			return last
		}
	}
	return host
}
