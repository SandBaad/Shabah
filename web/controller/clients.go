package controller

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/alireza0/x-ui/web/entity"
	"github.com/alireza0/x-ui/web/service"

	"github.com/gin-gonic/gin"
)

// ClientsController serves the Clients page: users as people.
type ClientsController struct {
	BaseController
	people service.PersonService
	xray   service.XrayService
}

func NewClientsController(g *gin.RouterGroup) *ClientsController {
	a := &ClientsController{}
	g = g.Group("/clients")
	g.POST("/list", a.list)
	g.POST("/save", a.save)
	g.POST("/delDepleted", a.delDepleted)
	g.POST("/bulk", a.bulk)
	g.POST("/group", a.group)
	g.POST("/filters", a.filterState)
	g.POST("/filters/:kind/save", a.filter(func(f *service.SiteFilter, c *gin.Context) error {
		return f.Save(c.PostForm("on") == "true", c.PostForm("all") == "true")
	}))
	g.POST("/filters/:kind/update", a.filter(func(f *service.SiteFilter, c *gin.Context) error { return f.Update() }))
	g.POST("/:id/clear/:what", func(c *gin.Context) {
		id, _ := strconv.Atoi(c.Param("id"))
		a.reply(c, "saved", false, a.people.ClearRecords(id, c.Param("what")))
	})
	g.POST("/:id/details", a.details)
	g.POST("/:id/del", a.do("deleted", func(id int, _ *gin.Context) (bool, error) { return a.people.Delete(id) }))
	g.POST("/:id/enable", a.do("saved", func(id int, c *gin.Context) (bool, error) { return a.people.SetEnable(id, c.PostForm("on") == "true") }))
	g.POST("/:id/filter/:kind", a.do("saved", func(id int, c *gin.Context) (bool, error) {
		f := filterByKind(c.Param("kind"))
		if f == nil {
			return false, errors.New("unknown filter")
		}
		return false, f.Choose(id, c.PostForm("on") == "true")
	}))
	g.POST("/:id/reset", a.do("trafficReset", func(id int, _ *gin.Context) (bool, error) { return a.people.ResetTraffic(id) }))
	g.POST("/:id/newKeys", a.do("newKeysDone", func(id int, _ *gin.Context) (bool, error) { return a.people.NewKeys(id) }))
	g.POST("/:id/forget", a.do("forgotten", func(id int, _ *gin.Context) (bool, error) { return false, a.people.Forget(id) }))
	g.POST("/:id/device/:item/:action", a.device)
	g.POST("/:id/ip/:item/:action", a.ip)
	return a
}

func (a *ClientsController) reply(c *gin.Context, text string, restart bool, err error) {
	if restart {
		a.xray.SetToNeedRestart()
	}
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	pureJsonMsg(c, http.StatusOK, true, I18nWeb(c, "sb."+text))
}

func (a *ClientsController) do(text string, f func(int, *gin.Context) (bool, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := strconv.Atoi(c.Param("id"))
		restart := false
		if err == nil {
			restart, err = f(id, c)
		}
		a.reply(c, text, restart, err)
	}
}

func (a *ClientsController) list(c *gin.Context) {
	l, err := a.people.List()
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: l})
}

func (a *ClientsController) save(c *gin.Context) {
	in := service.PersonInput{}
	if err := json.Unmarshal([]byte(c.PostForm("data")), &in); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	if in.Inbounds == nil {
		in.Inbounds = []int{} // nobody chosen is a choice too
	}
	restart, ids, err := a.people.Save(in)
	if restart {
		a.xray.SetToNeedRestart()
	}
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Msg: I18nWeb(c, "sb.saved"), Obj: ids})
}

func (a *ClientsController) details(c *gin.Context) {
	id, _ := strconv.Atoi(c.Param("id"))
	d, err := a.people.Details(id)
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: d})
}

func (a *ClientsController) delDepleted(c *gin.Context) {
	restart, _, err := a.people.DeleteDepleted()
	a.reply(c, "deleted", restart, err)
}

func (a *ClientsController) device(c *gin.Context) {
	id, _ := strconv.Atoi(c.Param("id"))
	item, _ := strconv.Atoi(c.Param("item"))
	restart, text, err := false, "saved", error(nil)
	switch c.Param("action") {
	case "block":
		restart, err = a.people.BlockDevice(id, item, c.PostForm("newKeys") == "true")
	case "unblock":
		after := service.UnblockedPlain
		restart, after, err = a.people.UnblockDevice(id, item)
		text = map[service.Unblocked]string{service.UnblockedPlain: "saved", service.UnblockedBack: "unblockedBack", service.UnblockedUpdate: "unblockedUpdate"}[after]
	case "forget":
		err = a.people.ForgetDevice(id, item)
	default:
		c.Status(http.StatusNotFound)
		return
	}
	a.reply(c, text, restart, err)
}

func (a *ClientsController) ip(c *gin.Context) {
	id, _ := strconv.Atoi(c.Param("id"))
	item, _ := strconv.Atoi(c.Param("item"))
	restart, err := a.people.BlockIP(id, item, c.Param("action") == "block")
	a.reply(c, "saved", restart, err)
}

// bulk applies one change to many clients.
func (a *ClientsController) bulk(c *gin.Context) {
	b := service.PersonBulk{}
	if err := json.Unmarshal([]byte(c.PostForm("data")), &b); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	restart, done, err := a.people.Bulk(b)
	if restart {
		a.xray.SetToNeedRestart()
	}
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Msg: strings.ReplaceAll(I18nWeb(c, "sb.bulkDone"), "{n}", strconv.Itoa(done)), Obj: done})
}

func (a *ClientsController) group(c *gin.Context) {
	a.reply(c, "saved", false, a.people.RenameGroup(c.PostForm("from"), c.PostForm("to")))
}

func filterByKind(kind string) *service.SiteFilter {
	switch kind {
	case "ads":
		return service.AdFilter
	case "adult":
		return service.AdultFilter
	}
	return nil
}

func (a *ClientsController) filterState(c *gin.Context) {
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: gin.H{"ads": service.AdFilter.State(), "adult": service.AdultFilter.State()}})
}

func (a *ClientsController) filter(do func(f *service.SiteFilter, c *gin.Context) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		f := filterByKind(c.Param("kind"))
		if f == nil {
			c.Status(http.StatusNotFound)
			return
		}
		if err := do(f, c); err != nil {
			pureJsonMsg(c, http.StatusOK, false, err.Error())
			return
		}
		a.filterState(c)
	}
}
