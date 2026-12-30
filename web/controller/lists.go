package controller

import (
	"encoding/json"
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
	g.POST("/links", func(c *gin.Context) {
		var f struct {
			Key   string   `json:"key"`
			Links []string `json:"links"`
		}
		if err := json.Unmarshal([]byte(c.PostForm("data")), &f); err != nil {
			after(c, err)
			return
		}
		after(c, service.SetListLinks(f.Key, f.Links))
	})
	g.POST("/check", func(c *gin.Context) {
		n, err := service.CheckListLink(c.Request.Context(), c.PostForm("key"), strings.TrimSpace(c.PostForm("url")))
		if err != nil {
			pureJsonMsg(c, http.StatusOK, false, err.Error())
			return
		}
		c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: n})
	})
	g.POST("/update/:key", func(c *gin.Context) { after(c, service.UpdateLists(c.Param("key"))) })
}

// entryOnly keeps a server that only passes connections on from being managed
// like one with configs.
func entryOnly(c *gin.Context) {
	path := strings.TrimPrefix(c.Request.URL.Path, c.GetString("base_path")+"xui/")
	if c.Request.Method != http.MethodGet && service.HandingOver() && !service.HandReads(path) {
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "sb.hoBusy"))
		c.Abort()
		return
	}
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
