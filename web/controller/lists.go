package controller

import (
	"net/http"
	"strings"

	"github.com/alireza0/x-ui/web/entity"
	"github.com/alireza0/x-ui/web/service"

	"github.com/gin-gonic/gin"
)

// NewListsController serves the lists that rules and filters go by.
func NewListsController(g *gin.RouterGroup) {
	g = g.Group("/lists")
	state := func(c *gin.Context) {
		c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: service.Lists()})
	}
	after := func(c *gin.Context, err error) {
		if err != nil {
			pureJsonMsg(c, http.StatusOK, false, err.Error())
			return
		}
		state(c)
	}
	g.POST("/state", state)
	g.POST("/names", func(c *gin.Context) {
		c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: service.ListNames()})
	})
	g.POST("/auto", func(c *gin.Context) { after(c, service.SetListsAuto(c.PostForm("on") == "true")) })
	g.POST("/update/:key", func(c *gin.Context) { after(c, service.UpdateLists(c.Param("key"))) })
}

// entryOnly keeps a server that only passes connections on from being managed
// like one with configs.
func entryOnly(c *gin.Context) {
	path := strings.TrimPrefix(c.Request.URL.Path, c.GetString("base_path")+"xui/")
	hides, makes := service.SlimHides(path), service.MakesInbound(path)
	if !(hides && service.PanelSlim() || makes && service.NoOwnConfigs()) {
		c.Next()
		return
	}
	if c.Request.Method == http.MethodGet && !isAjax(c) {
		c.Redirect(http.StatusFound, c.GetString("base_path")+"xui/")
	} else {
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "sb.mainManages"))
	}
	c.Abort()
}
