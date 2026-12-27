package controller

import (
	"net/http"

	"github.com/alireza0/x-ui/web/service"

	"github.com/gin-gonic/gin"
)

// UpdateController tells pages about new versions and installs them.
type UpdateController struct {
	BaseController
	updates service.SelfUpdateService
}

func NewUpdateController(g *gin.RouterGroup) *UpdateController {
	a := &UpdateController{}
	g = g.Group("/update")
	g.POST("/state", func(c *gin.Context) { a.updates.Look(); a.state(c) })
	g.POST("/check", func(c *gin.Context) { a.after(c, a.updates.CheckNow()) })
	g.POST("/channel", func(c *gin.Context) { a.after(c, a.updates.SetChannel(c.PostForm("channel"))) })
	g.POST("/start", func(c *gin.Context) { a.after(c, a.updates.Start(c.PostForm("version"), c.PostForm("all") == "true")) })
	// the servers that are behind: update them too, or leave them
	g.POST("/others", func(c *gin.Context) { a.after(c, a.updates.Others(c.PostForm("yes") == "true")) })
	return a
}

func (a *UpdateController) state(c *gin.Context) { jsonObj(c, a.updates.State(), nil) }

func (a *UpdateController) after(c *gin.Context, err error) {
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	a.state(c)
}
