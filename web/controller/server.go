package controller

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/web/entity"
	"github.com/alireza0/x-ui/web/global"
	"github.com/alireza0/x-ui/web/network"
	"github.com/alireza0/x-ui/web/service"

	"github.com/gin-gonic/gin"
)

var filenameRegex = regexp.MustCompile(`^[a-zA-Z0-9_\-.]+$`)

type ServerController struct {
	BaseController

	serverService service.ServerService
	panelService  service.PanelService

	statusMu          sync.Mutex
	lastStatus        *service.Status
	lastGetStatusTime time.Time

	lastVersions        []string
	lastGetVersionsTime time.Time
}

func NewServerController(g *gin.RouterGroup) *ServerController {
	a := &ServerController{
		lastGetStatusTime: time.Now(),
	}
	a.initRouter(g)
	a.startTask()
	return a
}

func (a *ServerController) initRouter(g *gin.RouterGroup) {
	g = g.Group("/server")

	g.Use(a.checkLogin)
	g.GET("/status", a.status)
	g.GET("/netHistory", a.netHistory)
	g.GET("/getDb", a.getDb)
	g.GET("/getConfigJson", a.getConfigJson)
	g.GET("/getNewmldsa65", a.getNewmldsa65)
	g.GET("/getNewVlessEnc", a.getNewVlessEnc)
	g.GET("/getXrayVersion", a.getXrayVersion)
	g.GET("/getNewX25519Cert", a.getNewX25519Cert)

	g.POST("/getNewEchCert", a.getNewEchCert)
	g.POST("/getNewSelfSignedCert", a.getNewSelfSignedCert)
	g.POST("/getCertHash", a.getCertHash)
	g.POST("/getTlsPing", a.getTlsPing)
	g.POST("/getMinecraftProfile", a.getMinecraftProfile)
	g.POST("/stopXrayService", a.stopXrayService)
	g.POST("/restartXrayService", a.restartXrayService)
	g.POST("/installXray/:version", a.installXray)
	g.POST("/logs/:count", a.getLogs)
	g.POST("/importDB", freshOnly(a.importDB))
	g.POST("/realityScan/start", a.realityScanStart)
	g.POST("/realityScan/state", a.realityScanState)
	g.POST("/realityScan/stop", a.realityScanStop)
}

func (a *ServerController) realityScanStart(c *gin.Context) {
	if err := service.StartRealityScan(c.PostForm("mode"), c.PostForm("target"), c.PostForm("ip")); err != nil {
		jsonMsg(c, "", err)
		return
	}
	jsonObj(c, service.RealityScanStatus(), nil)
}

func (a *ServerController) realityScanState(c *gin.Context) {
	jsonObj(c, service.RealityScanStatus(), nil)
}

func (a *ServerController) realityScanStop(c *gin.Context) {
	service.StopRealityScan()
	jsonObj(c, service.RealityScanStatus(), nil)
}

// refreshStatus is called with statusMu held.
func (a *ServerController) refreshStatus() {
	a.lastStatus = a.serverService.GetStatus(a.lastStatus)
	// the same number as the end of the chart, also right after a quiet time
	if p, ok := service.NetSpeed.Last(); ok {
		a.lastStatus.NetIO.Up, a.lastStatus.NetIO.Down = p.Up, p.Down
	}
}

// markWatched keeps the status fresh for the next minutes.
func (a *ServerController) markWatched() {
	a.statusMu.Lock()
	a.lastGetStatusTime = time.Now()
	a.statusMu.Unlock()
}

func (a *ServerController) startTask() {
	webServer := global.GetWebServer()
	c := webServer.GetCron()
	service.NetSpeed.Sample()
	c.AddFunc("@every 2s", service.NetSpeed.Sample)
	c.AddFunc("@every 2s", func() {
		a.statusMu.Lock()
		defer a.statusMu.Unlock()
		if time.Since(a.lastGetStatusTime) > time.Minute*3 {
			return
		}
		a.refreshStatus()
	})
}

func (a *ServerController) status(c *gin.Context) {
	a.statusMu.Lock()
	a.lastGetStatusTime = time.Now()
	// nobody was watching, so the last one is old
	if a.lastStatus == nil || time.Since(a.lastStatus.T) > 10*time.Second {
		a.refreshStatus()
	}
	status := a.lastStatus
	a.statusMu.Unlock()

	jsonObj(c, status, nil)
}

// netHistory returns the network speed of the last minutes, or only what came
// after the point the page already has.
func (a *ServerController) netHistory(c *gin.Context) {
	since, _ := strconv.ParseInt(c.Query("since"), 10, 64)
	points, seq, full := service.NetSpeed.Since(since)
	jsonObj(c, gin.H{"points": points, "seq": seq, "full": full}, nil)
}

func (a *ServerController) getXrayVersion(c *gin.Context) {
	now := time.Now()
	if now.Sub(a.lastGetVersionsTime) <= time.Minute {
		jsonObj(c, a.lastVersions, nil)
		return
	}

	versions, err := a.serverService.GetXrayVersions()
	if err != nil {
		jsonMsg(c, I18nWeb(c, "getVersion"), err)
		return
	}

	a.lastVersions = versions
	a.lastGetVersionsTime = time.Now()

	jsonObj(c, versions, nil)
}

func (a *ServerController) installXray(c *gin.Context) {
	version := c.Param("version")
	err := a.serverService.UpdateXray(version)
	jsonMsg(c, I18nWeb(c, "install")+" xray", err)
}

func (a *ServerController) stopXrayService(c *gin.Context) {
	a.markWatched()
	err := a.serverService.StopXrayService()
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	jsonMsg(c, "Xray stopped", err)
}

func (a *ServerController) restartXrayService(c *gin.Context) {
	err := a.serverService.RestartXrayService()
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	jsonMsg(c, "Xray restarted", err)
}

func (a *ServerController) getLogs(c *gin.Context) {
	count := c.Param("count")
	level := c.PostForm("level")
	syslog := c.PostForm("syslog")
	logs := a.serverService.GetLogs(count, level, syslog)
	jsonObj(c, logs, nil)
}

func (a *ServerController) getConfigJson(c *gin.Context) {
	configJson, err := a.serverService.GetConfigJson()
	if err != nil {
		jsonMsg(c, "get config.json", err)
		return
	}
	jsonObj(c, configJson, nil)
}

func (a *ServerController) getDb(c *gin.Context) {
	db, err := a.serverService.GetDb()
	if err != nil {
		jsonMsg(c, "get Database", err)
		return
	}

	filename := "x-ui.db"

	if !filenameRegex.MatchString(filename) {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid filename"))
		return
	}

	// Set the headers for the response
	c.Header("Content-Type", "application/octet-stream")
	c.Header("Content-Disposition", "attachment; filename="+filename)

	// Write the file contents to the response
	c.Writer.Write(db)
}

func (a *ServerController) importDB(c *gin.Context) {
	// Get the file from the request body
	file, _, err := c.Request.FormFile("db")
	if err != nil {
		jsonMsg(c, "Error reading db file", err)
		return
	}
	defer file.Close()
	defer a.markWatched()
	core, err := a.serverService.RestoreDB(file, c.Query("anyway") == "1")
	var refuses *service.CoreRefuses
	if errors.As(err, &refuses) {
		c.JSON(http.StatusOK, entity.Msg{Success: false, Msg: err.Error(), Obj: gin.H{"coreRefuses": refuses.Why.Error()}})
		return
	}
	if err != nil {
		jsonMsg(c, "", err)
		return
	}
	if core != nil {
		logger.Warning("the backup is restored, but Xray does not run with it: ", core)
	}
	if c.Query("restart") == "1" { // nobody is logged in after this, so the page cannot ask for it
		if err := a.panelService.RestartPanel(3 * time.Second); err != nil {
			logger.Warning("restart after the restore: ", err)
		}
	}
	jsonObj(c, "Import DB", nil)
}

func (a *ServerController) getNewX25519Cert(c *gin.Context) {
	cert, err := a.serverService.GetNewX25519Cert()
	if err != nil {
		jsonMsg(c, "get x25519 certificate", err)
		return
	}
	jsonObj(c, cert, nil)
}

func (a *ServerController) getNewmldsa65(c *gin.Context) {
	cert, err := a.serverService.GetNewmldsa65()
	if err != nil {
		jsonMsg(c, "get mldsa65 certificate", err)
		return
	}
	jsonObj(c, cert, nil)
}

func (a *ServerController) getNewEchCert(c *gin.Context) {
	sni := c.PostForm("sni")
	cert, err := a.serverService.GetNewEchCert(sni)
	if err != nil {
		jsonMsg(c, "get ech certificate", err)
		return
	}
	jsonObj(c, cert, nil)
}

func (a *ServerController) getNewSelfSignedCert(c *gin.Context) {
	sni := c.PostForm("sni")
	cert, err := network.GenerateSelfSignedCert(sni)
	if err != nil {
		jsonMsg(c, "generate self-signed certificate", err)
		return
	}
	jsonObj(c, cert, nil)
}

func (a *ServerController) getCertHash(c *gin.Context) {
	certFile := c.PostForm("certFile")
	certContent := c.PostForm("certContent")
	hashes, err := network.GetCertHash(certFile, certContent)
	if err != nil {
		jsonMsg(c, "get certificate hash", err)
		return
	}
	jsonObj(c, hashes, nil)
}

func (a *ServerController) getMinecraftProfile(c *gin.Context) {
	profile, err := a.serverService.GetMinecraftProfile(c.PostForm("username"))
	if err != nil {
		jsonMsg(c, "get Minecraft profile", err)
		return
	}
	jsonObj(c, profile, nil)
}

func (a *ServerController) getTlsPing(c *gin.Context) {
	domain := c.PostForm("domain")
	port := c.PostForm("port")
	tlsPing, err := network.GetTlsPing(domain, port)
	if err != nil {
		jsonMsg(c, "get tls ping", err)
		return
	}
	jsonObj(c, tlsPing, nil)
}

func (a *ServerController) getNewVlessEnc(c *gin.Context) {
	out, err := a.serverService.GetNewVlessEnc()
	if err != nil {
		jsonMsg(c, "Failed to generate vless encryption config", err)
		return
	}
	jsonObj(c, out, nil)
}
