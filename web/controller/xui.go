package controller

import (
	"strings"

	"github.com/gin-gonic/gin"
)

type XUIController struct {
	BaseController

	inboundController     *InboundController
	outboundController    *OutboundController
	routingRuleController *RoutingRuleController
	settingController     *SettingController
	xraySettingController *XraySettingController
}

func NewXUIController(g *gin.RouterGroup) *XUIController {
	a := &XUIController{}
	a.initRouter(g)
	return a
}

func (a *XUIController) initRouter(g *gin.RouterGroup) {
	g = g.Group("/xui")
	g.Use(a.checkLogin, tellVersion, entryOnly)

	for _, p := range PageList {
		if sub, ok := strings.CutPrefix(p.Path, "xui"); ok {
			g.GET(sub, func(c *gin.Context) { ServePage(c, p) })
		}
	}

	a.inboundController = NewInboundController(g)
	a.outboundController = NewOutboundController(g)
	a.routingRuleController = NewRoutingRuleController(g)
	a.settingController = NewSettingController(g)
	a.xraySettingController = NewXraySettingController(g)
	NewNodesController(g)
	NewClientsController(g)
	NewLiveController(g)
	NewUpdateController(g)
	NewReachController(g)
	NewListsController(g)
}
