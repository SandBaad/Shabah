package controller

import (
	"github.com/alireza0/x-ui/config"
	"net/http"
	"strings"
	"time"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/web/entity"
	"github.com/alireza0/x-ui/web/service"

	"github.com/gin-gonic/gin"
)

// NodesController serves the "Servers" page: the multi-server network.
type NodesController struct {
	clusterService service.ClusterService
	rolloutService service.RolloutService
}

func NewNodesController(g *gin.RouterGroup) *NodesController {
	a := &NodesController{}
	n := g.Group("/nodes")
	n.POST("/list", a.list)
	n.POST("/invite", a.invite)
	n.POST("/approve", a.approve)
	n.POST("/remove", a.remove)
	n.POST("/update", a.update)
	n.POST("/self", a.self)
	n.POST("/own", a.own)
	n.POST("/mirror", a.mirror)
	n.POST("/mirror/wake", a.mirrorWake)
	n.POST("/mirror/setup", a.mirrorSetup)
	n.POST("/mirror/state", a.mirrorState)
	n.POST("/mirror/keep", a.mirrorKeep)
	n.POST("/serve", a.serve)
	n.POST("/serve/check", a.serveCheck)
	n.POST("/serve/start", freshOnly(a.serveStart))
	n.POST("/serve/back", freshOnly(a.serveBack))
	n.POST("/serve/dns", freshOnly(a.serveDNS))
	n.POST("/serve/limit", a.serveLimit)
	n.POST("/handover", freshOnly(a.handover))
	n.POST("/handover/cancel", a.handoverCancel)
	n.POST("/smart", a.smart)
	n.POST("/try", a.try)
	n.POST("/way", a.way)
	n.POST("/relay/save", a.relaySave)
	n.POST("/relay/del", a.relayDel)
	n.POST("/reinvite", a.reinvite)
	n.POST("/join", a.join)
	n.POST("/join/state", a.joinState)
	n.POST("/join/cancel", a.joinCancel)
	n.POST("/links", a.links)
	n.POST("/links/test", a.linkTest)
	n.POST("/leave", a.leave)
	n.POST("/versions", a.versions)
	n.POST("/versions/:action", a.versionsAction)
	return a
}

type nodeForm struct {
	ID   int    `json:"id" form:"id"`
	Name string `json:"name" form:"name"`
	Role string `json:"role" form:"role"`
	Host string `json:"host" form:"host"`
	// public IPv4 of the new server, for the GRE link used if direct is filtered
	PeerIP string `json:"peerIp" form:"peerIp"`
	// public IPv4 of a server, set by hand when it reports a wrong one
	Endpoint *string `json:"endpoint" form:"endpoint"`
}

type joinForm struct {
	Code string `json:"code" form:"code"`
}

func (a *NodesController) list(c *gin.Context) {
	v, err := a.clusterService.View()
	jsonObj(c, v, err)
}

func (a *NodesController) invite(c *gin.Context) {
	f := &nodeForm{}
	if err := c.ShouldBind(f); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	if strings.TrimSpace(f.PeerIP) == "" && strings.TrimSpace(f.Host) == "" {
		pureJsonMsg(c, http.StatusOK, false, service.ErrPeerIP.Error())
		return
	}
	inv, err := a.clusterService.Invite(f.Name, f.Role, f.Host, strings.TrimSpace(f.PeerIP))
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: inv})
}

func (a *NodesController) approve(c *gin.Context) {
	f, ok := bindNode(c, true)
	if !ok {
		return
	}
	err := a.clusterService.Approve(f.ID)
	jsonMsg(c, I18nWeb(c, "pages.nodes.approved"), err)
}

func (a *NodesController) remove(c *gin.Context) {
	f, ok := bindNode(c, true)
	if !ok {
		return
	}
	err := a.clusterService.Remove(f.ID)
	jsonMsg(c, I18nWeb(c, "pages.nodes.removed"), err)
}

func (a *NodesController) update(c *gin.Context) {
	f, ok := bindNode(c, true)
	if !ok {
		return
	}
	err := a.clusterService.Rename(f.ID, f.Name, f.Role)
	if err == nil && f.Endpoint != nil {
		err = a.clusterService.SetEndpoint(f.ID, strings.TrimSpace(*f.Endpoint))
		if err == nil {
			(&service.RelayService{}).ApplySelf()
		}
	}
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), err)
}

func (a *NodesController) self(c *gin.Context) {
	f, ok := bindNode(c, false)
	if !ok {
		return
	}
	err := a.clusterService.SetSelf(f.Name, f.Role)
	if err == nil && f.Host != "" {
		err = a.clusterService.SetHost(f.Host)
	}
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), err)
}

// own allows an entry server configs of its own, or takes that back.
func (a *NodesController) own(c *gin.Context) {
	f, ok := bindNode(c, true)
	if !ok {
		return
	}
	err := a.clusterService.SetOwn(f.ID, c.PostForm("on") == "true")
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), err)
}

// bindNode reads the form and refuses bad input instead of acting on zero values.
func bindNode(c *gin.Context, needID bool) (*nodeForm, bool) {
	f := &nodeForm{}
	if err := c.ShouldBind(f); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return nil, false
	}
	if needID && f.ID <= 0 {
		pureJsonMsg(c, http.StatusOK, false, "missing server id")
		return nil, false
	}
	return f, true
}

func (a *NodesController) relaySave(c *gin.Context) {
	r := &model.Relay{}
	if err := c.ShouldBind(r); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	err := (&service.RelayService{}).Save(r)
	jsonMsg(c, I18nWeb(c, "pages.nodes.routeSaved"), err)
}

func (a *NodesController) relayDel(c *gin.Context) {
	f, ok := bindNode(c, true)
	if !ok {
		return
	}
	err := (&service.RelayService{}).Delete(f.ID)
	jsonMsg(c, I18nWeb(c, "pages.nodes.routeRemoved"), err)
}

// join starts joining a main panel from this panel (the same as "shabah node join").
func (a *NodesController) join(c *gin.Context) {
	f := &joinForm{}
	if err := c.ShouldBind(f); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	if err := service.StartJoin(f.Code); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: service.JoinStatus()})
}

func (a *NodesController) joinState(c *gin.Context) {
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: service.JoinStatus()})
}

func (a *NodesController) joinCancel(c *gin.Context) {
	service.CancelJoin()
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: service.JoinStatus()})
}

// links reports the live quality of this server's tunnels.
func (a *NodesController) links(c *gin.Context) {
	l, warn := service.Links()
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: gin.H{"links": l, "warning": warn, "agent": service.GetAgentStat(), "now": time.Now().Unix()}})
}

func (a *NodesController) linkTest(c *gin.Context) {
	var f struct {
		Name string `json:"name" form:"name"`
	}
	if err := c.ShouldBind(&f); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	r, err := service.TestLink(f.Name)
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: r})
}

// leave disconnects this server from its main panel (the same as "shabah node leave").
func (a *NodesController) leave(c *gin.Context) {
	confirmed, err := service.LeaveCluster(3*time.Second, 2*time.Minute)
	service.LookSlim()
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: gin.H{"confirmed": confirmed}})
}

// reinvite makes a new code for a server that left or stopped reporting.
func (a *NodesController) reinvite(c *gin.Context) {
	f := &nodeForm{}
	if err := c.ShouldBind(f); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	if strings.TrimSpace(f.PeerIP) == "" && strings.TrimSpace(f.Host) == "" {
		pureJsonMsg(c, http.StatusOK, false, service.ErrPeerIP.Error())
		return
	}
	inv, err := a.clusterService.Reinvite(f.ID, f.Host, strings.TrimSpace(f.PeerIP))
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: inv})
}

// versions reports the Xray and Shabah version of every server.
func (a *NodesController) versions(c *gin.Context) {
	v, err := a.rolloutService.View()
	jsonObj(c, v, err)
}

func (a *NodesController) versionsAction(c *gin.Context) {
	var err error
	switch c.Param("action") {
	case "retry":
		err = a.rolloutService.Retry()
	case "cancel":
		err = a.rolloutService.Cancel()
	case "others":
		err = a.rolloutService.Answer(config.GetVersion(), true)
	case "autoOn", "autoOff":
		err = a.rolloutService.SetAuto(c.Param("action") == "autoOn")
	default:
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	a.versions(c)
}

// mirror makes a server the backup of this one, live or asleep, or ends that.
func (a *NodesController) mirror(c *gin.Context) {
	var f struct {
		ID   int    `form:"id"`
		Mode string `form:"mode"`
	}
	if err := c.ShouldBind(&f); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), a.clusterService.SetMirror(f.ID, f.Mode))
}

// mirrorSetup makes a server the backup and looks at everything it will need.
func (a *NodesController) mirrorSetup(c *gin.Context) {
	var f struct {
		ID   int    `form:"id"`
		Mode string `form:"mode"`
	}
	if err := c.ShouldBind(&f); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	if err := a.clusterService.StartMirrorSetup(f.ID, f.Mode); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	a.mirrorState(c)
}

func (a *NodesController) mirrorState(c *gin.Context) {
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: a.clusterService.MirrorSetup()})
}

func (a *NodesController) mirrorWake(c *gin.Context) {
	var f struct {
		ID int  `form:"id"`
		On bool `form:"on"`
	}
	if err := c.ShouldBind(&f); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), a.clusterService.WakeMirror(f.ID, f.On))
}

// mirrorKeep is called on the backup: the main server is gone for good.
func (a *NodesController) mirrorKeep(c *gin.Context) {
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), service.KeepMirror())
}

// serve says who serves and how far a move is. The page translates the errors
// of these, each is one word and maybe a reason.
func (a *NodesController) serve(c *gin.Context) {
	v, err := a.clusterService.ServeView()
	serveAnswer(c, v, err)
}

func (a *NodesController) serveCheck(c *gin.Context) {
	v, err := a.clusterService.CheckServe(c.Request.Context())
	serveAnswer(c, v, err)
}

func (a *NodesController) serveStart(c *gin.Context) {
	if err := a.clusterService.StartServe(c.PostForm("name")); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	a.serve(c)
}

func (a *NodesController) serveBack(c *gin.Context) {
	if err := a.clusterService.ServeBack(c.PostForm("address")); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	a.serve(c)
}

// handover makes the backup the main server, and this one its backup.
func (a *NodesController) handover(c *gin.Context) {
	if err := a.clusterService.StartHandover(); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	a.serve(c)
}

func (a *NodesController) handoverCancel(c *gin.Context) {
	if err := a.clusterService.CancelHandover(); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	a.serve(c)
}

// serveDNS looks at the record with the token of the owner, or changes it.
func (a *NodesController) serveDNS(c *gin.Context) {
	v, err := a.clusterService.MoveName(c.Request.Context(), c.PostForm("token"), c.PostForm("from"), c.PostForm("apply") == "true")
	serveAnswer(c, v, err)
}

func (a *NodesController) serveLimit(c *gin.Context) {
	var f struct {
		ID    int    `form:"id"`
		Limit int64  `form:"limit"`
		Day   int    `form:"day"`
		Count string `form:"count"`
		Used  int64  `form:"used"`
	}
	if err := c.ShouldBind(&f); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), a.clusterService.SetEntryLimit(f.ID, f.Limit, f.Day, f.Count, f.Used))
}

func serveAnswer(c *gin.Context, v any, err error) {
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: v})
}

func (a *NodesController) smart(c *gin.Context) {
	var f struct {
		On bool `form:"on"`
	}
	if err := c.ShouldBind(&f); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), (&service.TunnelService{}).SetSmart(f.On))
}

func (a *NodesController) way(c *gin.Context) {
	var f struct {
		Pair int    `form:"pair"`
		Way  string `form:"way"`
	}
	if err := c.ShouldBind(&f); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), (&service.TunnelService{}).SetFixed(f.Pair, f.Way))
}

func (a *NodesController) try(c *gin.Context) { jsonObj(c, service.TryLink(c.PostForm("name")), nil) }
