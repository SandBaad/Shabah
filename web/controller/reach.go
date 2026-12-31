package controller

import (
	"net/http"

	"github.com/alireza0/x-ui/web/service"

	"github.com/gin-gonic/gin"
)

// ReachController serves the page that watches for filtering.
type ReachController struct{ BaseController }

func NewReachController(g *gin.RouterGroup) *ReachController {
	a := &ReachController{}
	g = g.Group("/reach")
	g.POST("/now", func(c *gin.Context) { jsonObj(c, service.ReachView(c.GetString("lang")), nil) })
	g.POST("/net/:asn", func(c *gin.Context) { jsonObj(c, service.ReachNetwork(c.Param("asn")), nil) })
	g.POST("/details/:what", func(c *gin.Context) { jsonObj(c, service.ReachDetails(c.Param("what"), c.GetString("lang")), nil) })
	g.POST("/observer", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		jsonObj(c, service.ReachObserverStatus(), nil)
	})
	g.POST("/enable", a.enable)
	g.POST("/learn", a.learn)
	return a
}

// enable leaves the core alone: starting it anew would cut everybody off. It
// begins or stops telling about strangers the next time it starts.
func (a *ReachController) enable(c *gin.Context) {
	if err := service.SetReach(c.PostForm("on") == "true"); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	pureJsonMsg(c, http.StatusOK, true, I18nWeb(c, "sb.saved"))
}

// learn lets the observer look at the connections themselves, for its models.
func (a *ReachController) learn(c *gin.Context) {
	if err := service.SetReachLearn(c.PostForm("on") == "true"); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	pureJsonMsg(c, http.StatusOK, true, I18nWeb(c, "sb.saved"))
}
