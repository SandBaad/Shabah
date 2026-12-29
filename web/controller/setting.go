package controller

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/util/password"
	"github.com/alireza0/x-ui/web/entity"
	"github.com/alireza0/x-ui/web/global"
	"github.com/alireza0/x-ui/web/service"
	"github.com/alireza0/x-ui/web/session"

	"github.com/gin-gonic/gin"
)

type updateUserForm struct {
	OldUsername string `json:"oldUsername" form:"oldUsername"`
	OldPassword string `json:"oldPassword" form:"oldPassword"`
	NewUsername string `json:"newUsername" form:"newUsername"`
	NewPassword string `json:"newPassword" form:"newPassword"`
}

type codeForm struct {
	Code string `json:"code" form:"code"`
}

type guardForm struct {
	Enable      bool `json:"enable" form:"enable"`
	MaxAttempts int  `json:"maxAttempts" form:"maxAttempts"`
	LockMinutes int  `json:"lockMinutes" form:"lockMinutes"`
}

type ipForm struct {
	IP string `json:"ip" form:"ip"`
}

type SettingController struct {
	securityService service.SecurityService
	passkeyService  service.PasskeyService
	settingService  service.SettingService
	userService     service.UserService
	panelService    service.PanelService
}

func NewSettingController(g *gin.RouterGroup) *SettingController {
	a := &SettingController{}
	a.initRouter(g)
	return a
}

func (a *SettingController) initRouter(g *gin.RouterGroup) {
	g = g.Group("/setting")

	g.POST("/all", a.getAllSetting)
	g.POST("/defaultSettings", a.getDefaultSettings)
	g.POST("/update", a.updateSetting)
	g.POST("/updateUser", a.updateUser)
	g.POST("/restartPanel", a.restartPanel)
	g.POST("/testMail", a.testMail)
	g.POST("/subVia", a.subVia)
	g.GET("/getDefaultJsonConfig", a.getDefaultXrayConfig)

	sec := g.Group("/security")
	sec.POST("/status", a.securityStatus)
	sec.POST("/again", a.again)
	sec.POST("/setup", freshOnly(a.twoFactorSetup))
	sec.POST("/confirm", freshOnly(a.twoFactorConfirm))
	sec.POST("/disable", a.twoFactorDisable)
	sec.POST("/backupCodes", a.twoFactorBackupCodes)
	sec.POST("/guard", freshOnly(a.updateGuard))
	sec.POST("/unblock", a.unblockIp)
	sec.POST("/passkeys", a.passkeyList)
	sec.POST("/passkey/registerBegin", freshOnly(a.passkeyRegisterBegin))
	sec.POST("/passkey/registerFinish", a.passkeyRegisterFinish)
	sec.POST("/passkey/delete", freshOnly(a.passkeyDelete))
	sec.POST("/loginStyle", a.setLoginStyle)
}

// securityFail sends a short, translated error for wrong codes, or the raw error otherwise.
func (a *SettingController) securityFail(c *gin.Context, err error) {
	if errors.Is(err, service.ErrTwoFactorBadCode) || errors.Is(err, service.ErrTwoFactorNotPending) {
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "pages.settings.security.toasts.failed"))
		return
	}
	pureJsonMsg(c, http.StatusOK, false, err.Error())
}

// stay gives this browser a new session after all of them were ended.
func stay(c *gin.Context, user *model.User) {
	if err := session.Start(c, user); err != nil {
		logger.Warning("login: ", err)
	}
}

// again takes the password once more before something important is changed.
func (a *SettingController) again(c *gin.Context) {
	ip := loginClientIp(c)
	if locked, _ := a.securityService.GuardCheck(ip); locked {
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "pages.login.toasts.tooManyAttempts"))
		return
	}
	user := session.GetLoginUser(c)
	if !password.Same(user.Password, c.PostForm("password")) {
		a.securityService.GuardFail(ip)
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "sb.againWrong"))
		return
	}
	if a.securityService.TwoFactorEnabled() && !a.securityService.VerifyLoginCode(c.PostForm("code")) {
		a.securityService.GuardFail(ip)
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "pages.login.toasts.wrongTwoFactorCode"))
		return
	}
	a.securityService.GuardSuccess(ip)
	if err := session.Refresh(c); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	pureJsonMsg(c, http.StatusOK, true, "")
}

func (a *SettingController) securityStatus(c *gin.Context) {
	st, err := a.securityService.Status()
	jsonObj(c, st, err)
}

func (a *SettingController) twoFactorSetup(c *gin.Context) {
	account := ""
	if u := session.GetLoginUser(c); u != nil {
		account = u.Username
	}
	host := c.Request.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	setup, err := a.securityService.BeginSetup(account, host)
	jsonObj(c, setup, err)
}

func (a *SettingController) twoFactorConfirm(c *gin.Context) {
	form := &codeForm{}
	if err := c.ShouldBind(form); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.settings.security.toasts.failed"), err)
		return
	}
	user := session.GetLoginUser(c)
	codes, err := a.securityService.ConfirmSetup(form.Code)
	if err != nil {
		a.securityFail(c, err)
		return
	}
	stay(c, user)
	c.JSON(http.StatusOK, entity.Msg{Success: true, Msg: I18nWeb(c, "pages.settings.security.toasts.enabled"), Obj: codes})
}

func (a *SettingController) twoFactorDisable(c *gin.Context) {
	form := &codeForm{}
	if err := c.ShouldBind(form); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.settings.security.toasts.failed"), err)
		return
	}
	user := session.GetLoginUser(c)
	if err := a.securityService.Disable(form.Code); err != nil {
		a.securityFail(c, err)
		return
	}
	stay(c, user)
	pureJsonMsg(c, http.StatusOK, true, I18nWeb(c, "pages.settings.security.toasts.disabled"))
}

func (a *SettingController) twoFactorBackupCodes(c *gin.Context) {
	form := &codeForm{}
	if err := c.ShouldBind(form); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.settings.security.toasts.failed"), err)
		return
	}
	codes, err := a.securityService.RegenerateBackupCodes(form.Code)
	if err != nil {
		a.securityFail(c, err)
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Msg: I18nWeb(c, "pages.settings.security.toasts.newCodes"), Obj: codes})
}

func (a *SettingController) updateGuard(c *gin.Context) {
	form := &guardForm{}
	if err := c.ShouldBind(form); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), err)
		return
	}
	err := a.securityService.UpdateGuard(form.Enable, form.MaxAttempts, form.LockMinutes)
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), err)
}

func (a *SettingController) unblockIp(c *gin.Context) {
	form := &ipForm{}
	if err := c.ShouldBind(form); err != nil || form.IP == "" {
		jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), errors.New("invalid ip"))
		return
	}
	a.securityService.Unblock(form.IP)
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), nil)
}

func (a *SettingController) getAllSetting(c *gin.Context) {
	allSetting, err := a.settingService.GetAllSetting()
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.settings.toasts.getSettings"), err)
		return
	}
	if allSetting.SmtpPass != "" {
		allSetting.SmtpPass = keepSecret // never shown again
	}
	jsonObj(c, allSetting, nil)
}

func (a *SettingController) getDefaultSettings(c *gin.Context) {
	result, err := a.settingService.GetDefaultSettings(c.Request.Host)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.settings.toasts.getSettings"), err)
		return
	}
	jsonObj(c, result, nil)
}

func (a *SettingController) updateSetting(c *gin.Context) {
	allSetting := &entity.AllSetting{}
	err := c.ShouldBind(allSetting)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), err)
		return
	}
	if allSetting.SmtpPass == keepSecret {
		allSetting.SmtpPass = a.settingService.MailConfig().Pass
	}
	before := a.settingService.SubFingerprint()
	err = a.settingService.UpdateAllSetting(allSetting)
	if err == nil && a.settingService.SubFingerprint() != before {
		// takes effect at once, and its port opens or closes with it
		err = errors.Join(global.GetSubServer().Reload(), (&service.RelayService{}).KeepSubVia())
		(&service.FirewallService{}).SyncAsync()
		if err != nil {
			err = errors.New(I18nWeb(c, "sb.subNotStarted") + " " + err.Error())
		}
	}
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), err)
}

func (a *SettingController) updateUser(c *gin.Context) {
	form := &updateUserForm{}
	err := c.ShouldBind(form)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), err)
		return
	}
	user := session.GetLoginUser(c)
	ip := loginClientIp(c)
	if locked, _ := a.securityService.GuardCheck(ip); locked {
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "pages.login.toasts.tooManyAttempts"))
		return
	}
	if user.Username != form.OldUsername || !password.Same(user.Password, form.OldPassword) {
		a.securityService.GuardFail(ip)
		jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifyUser"), errors.New(I18nWeb(c, "pages.settings.toasts.originalUserPassIncorrect")))
		return
	}
	if form.NewUsername == "" || form.NewPassword == "" {
		jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifyUser"), errors.New(I18nWeb(c, "pages.settings.toasts.userPassMustBeNotEmpty")))
		return
	}
	err = a.userService.UpdateUser(user.Id, form.NewUsername, form.NewPassword)
	if err == nil {
		stay(c, user)
	}
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifyUser"), err)
}

func (a *SettingController) restartPanel(c *gin.Context) {
	err := a.panelService.RestartPanel(time.Second * 3)
	jsonMsg(c, I18nWeb(c, "pages.settings.restartPanel"), err)
}

func (a *SettingController) getDefaultXrayConfig(c *gin.Context) {
	defaultJsonConfig, err := a.settingService.GetDefaultXrayConfig()
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.settings.toasts.getSettings"), err)
		return
	}
	jsonObj(c, defaultJsonConfig, nil)
}

type nameForm struct {
	Name string `json:"name" form:"name"`
	ID   string `json:"id" form:"id"`
}

func (a *SettingController) passkeyList(c *gin.Context) {
	usable, _, style := a.passkeyService.Available(c.Request)
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: gin.H{"usable": usable, "style": style, "list": a.passkeyService.List()}})
}

func (a *SettingController) passkeyRegisterBegin(c *gin.Context) {
	form := &nameForm{}
	_ = c.ShouldBind(form)
	options, token, err := a.passkeyService.BeginRegistration(c.Request, form.Name)
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: gin.H{"options": options, "token": token}})
}

func (a *SettingController) passkeyRegisterFinish(c *gin.Context) {
	info, err := a.passkeyService.FinishRegistration(c.Request, c.Query("token"))
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "pages.settings.security.passkeyFailed"))
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Msg: I18nWeb(c, "pages.settings.security.passkeyAdded"), Obj: info})
}

func (a *SettingController) passkeyDelete(c *gin.Context) {
	form := &nameForm{}
	if err := c.ShouldBind(form); err != nil || form.ID == "" {
		pureJsonMsg(c, http.StatusOK, false, "invalid id")
		return
	}
	user := session.GetLoginUser(c)
	err := a.passkeyService.Delete(form.ID)
	if err == nil {
		stay(c, user)
	}
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), err)
}

func (a *SettingController) setLoginStyle(c *gin.Context) {
	form := &nameForm{}
	_ = c.ShouldBind(form)
	err := a.passkeyService.SetLoginStyle(form.Name)
	jsonMsg(c, I18nWeb(c, "pages.settings.toasts.modifySettings"), err)
}

// keepSecret stands for a password that is saved but not sent to the page.
const keepSecret = "••••••••"

// testMail sends a message with the values on the page, saved or not.
func (a *SettingController) testMail(c *gin.Context) {
	port, _ := strconv.Atoi(c.PostForm("smtpPort"))
	m := service.MailConfig{Host: strings.TrimSpace(c.PostForm("smtpHost")), Port: port, User: strings.TrimSpace(c.PostForm("smtpUser")), Pass: c.PostForm("smtpPass"),
		From: strings.TrimSpace(c.PostForm("smtpFrom")), Name: c.PostForm("smtpName"), To: c.PostForm("smtpTo"), Security: c.PostForm("smtpSecurity")}
	if m.Pass == keepSecret {
		m.Pass = a.settingService.MailConfig().Pass
	}
	if err := m.Send(I18nWeb(c, "sb.testMailTitle"), I18nWeb(c, "sb.testMailText")); err != nil {
		detail := err.Error()
		if errors.Is(err, service.ErrMailSetup) {
			detail = I18nWeb(c, "sb.mailIncomplete")
		}
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "sb.testMailFail")+" "+detail)
		return
	}
	pureJsonMsg(c, http.StatusOK, true, I18nWeb(c, "sb.testMailSent"))
}

// subVia says which servers subscriptions can be fetched through, and changes it.
func (a *SettingController) subVia(c *gin.Context) {
	relays := service.RelayService{}
	if v, ok := c.GetPostForm("node"); ok {
		node, _ := strconv.Atoi(v)
		err := relays.SetSubVia(node)
		if err == nil {
			err = global.GetSubServer().Reload()
		}
		if err != nil {
			text := err.Error()
			switch {
			case errors.Is(err, service.ErrSubViaOff):
				text = I18nWeb(c, "sb.subViaOff")
			case errors.Is(err, service.ErrSubViaOwn):
				text = I18nWeb(c, "sb.subViaOwn")
			case errors.Is(err, service.ErrRelayInUse):
				text = I18nWeb(c, "sb.subViaBusy")
			}
			pureJsonMsg(c, http.StatusOK, false, text)
			return
		}
	}
	v, err := (&service.ClusterService{}).View()
	if err != nil {
		jsonObj(c, nil, err)
		return
	}
	servers := []gin.H{}
	for _, n := range v.Nodes {
		if n.Status == "active" {
			servers = append(servers, gin.H{"id": n.Id, "name": n.Name})
		}
	}
	jsonObj(c, gin.H{"node": relays.SubVia(), "servers": servers}, nil)
}
