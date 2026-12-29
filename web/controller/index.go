package controller

import (
	"net/http"
	"text/template"
	"time"

	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/web/entity"
	"github.com/alireza0/x-ui/web/service"
	"github.com/alireza0/x-ui/web/session"

	"github.com/gin-gonic/gin"
)

type LoginForm struct {
	Username      string `json:"username" form:"username"`
	Password      string `json:"password" form:"password"`
	TwoFactorCode string `json:"twoFactorCode" form:"twoFactorCode"`
}

type IndexController struct {
	BaseController

	settingService  service.SettingService
	userService     service.UserService
	securityService service.SecurityService
	passkeyService  service.PasskeyService
	tgbot           service.Tgbot
}

func NewIndexController(g *gin.RouterGroup) *IndexController {
	a := &IndexController{}
	a.initRouter(g)
	return a
}

func (a *IndexController) initRouter(g *gin.RouterGroup) {
	g.GET("/", a.index)
	g.POST("/login", a.login)
	g.POST("/passkey/available", a.passkeyAvailable)
	g.POST("/passkey/begin", a.passkeyBegin)
	g.POST("/passkey/finish", a.passkeyFinish)
	g.GET("/logout", a.logout)
}

func (a *IndexController) index(c *gin.Context) {
	if session.IsLogin(c) {
		c.Redirect(http.StatusTemporaryRedirect, "xui/")
		return
	}
	ServePage(c, PageList[0])
}

func (a *IndexController) login(c *gin.Context) {
	var form LoginForm
	err := c.ShouldBind(&form)
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "pages.login.toasts.invalidFormData"))
		return
	}
	if form.Username == "" {
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "pages.login.toasts.emptyUsername"))
		return
	}
	if form.Password == "" {
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "pages.login.toasts.emptyPassword"))
		return
	}

	ip := loginClientIp(c)
	if locked, wait := a.securityService.GuardCheck(ip); locked {
		secs := int(wait.Seconds()) + 1
		logger.Warningf("login blocked for %s (%ds left)", ip, secs)
		c.JSON(http.StatusOK, entity.Msg{
			Success: false,
			Msg:     I18nWeb(c, "pages.login.toasts.tooManyAttempts"),
			Obj:     gin.H{"locked": true, "retryAfter": secs},
		})
		return
	}

	user, err := a.userService.CheckUser(form.Username, form.Password)
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "sb.loginBusy"))
		return
	}
	timeStr := time.Now().Format("2006-01-02 15:04:05")
	safeUser := template.HTMLEscapeString(form.Username)
	if user == nil {
		// never write the attempted password to the log
		logger.Infof("wrong username or password for \"%s\" from %s", safeUser, ip)
		a.tgbot.UserLoginNotify(safeUser, ip, timeStr, 0)
		service.Notify(service.EventLoginFail, "", safeUser+"\n"+ip)
		obj := gin.H{}
		if a.securityService.GuardFail(ip) {
			_, wait := a.securityService.GuardCheck(ip)
			obj = gin.H{"locked": true, "retryAfter": int(wait.Seconds()) + 1}
		}
		c.JSON(http.StatusOK, entity.Msg{Success: false, Msg: I18nWeb(c, "pages.login.toasts.wrongUsernameOrPassword"), Obj: obj})
		return
	}

	if a.securityService.TwoFactorEnabled() {
		if form.TwoFactorCode == "" {
			// password is right: ask for the second step (not counted as a failure)
			c.JSON(http.StatusOK, entity.Msg{Success: false, Msg: "", Obj: gin.H{"twoFactorRequired": true}})
			return
		}
		if !a.securityService.VerifyLoginCode(form.TwoFactorCode) {
			logger.Infof("wrong two-step code for \"%s\" from %s", safeUser, ip)
			lockedNow := a.securityService.GuardFail(ip)
			obj := gin.H{"twoFactorRequired": true}
			if lockedNow {
				_, wait := a.securityService.GuardCheck(ip)
				obj["locked"] = true
				obj["retryAfter"] = int(wait.Seconds()) + 1
			}
			c.JSON(http.StatusOK, entity.Msg{Success: false, Msg: I18nWeb(c, "pages.login.toasts.wrongTwoFactorCode"), Obj: obj})
			return
		}
	}

	a.securityService.GuardSuccess(ip)
	logger.Infof("%s Successful Login ,Ip Address: %s\n", safeUser, ip)
	a.tgbot.UserLoginNotify(safeUser, ip, timeStr, 1)
	service.Notify(service.EventLogin, ip, safeUser+"\n"+ip)

	err = session.Start(c, user)
	if err == nil {
		logger.Infof("%s logged in successfully", user.Username)
	} else {
		logger.Error("Unable to set login user")
	}
	jsonMsg(c, I18nWeb(c, "pages.login.toasts.successLogin"), err)
}

func (a *IndexController) logout(c *gin.Context) {
	user := session.GetLoginUser(c)
	if user != nil {
		logger.Infof("%s logged out successfully", user.Username)
	}
	if err := session.End(c); err != nil {
		logger.Warning("logout: ", err)
	}
	c.Redirect(http.StatusTemporaryRedirect, c.GetString("base_path"))
}

func (a *IndexController) passkeyAvailable(c *gin.Context) {
	usable, registered, style := a.passkeyService.Available(c.Request)
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: gin.H{"usable": usable, "registered": registered, "style": style}})
}

func (a *IndexController) passkeyBegin(c *gin.Context) {
	ip := loginClientIp(c)
	if locked, wait := a.securityService.GuardCheck(ip); locked {
		c.JSON(http.StatusOK, entity.Msg{Success: false, Msg: I18nWeb(c, "pages.login.toasts.tooManyAttempts"),
			Obj: gin.H{"locked": true, "retryAfter": int(wait.Seconds()) + 1}})
		return
	}
	options, token, err := a.passkeyService.BeginLogin(c.Request)
	if err != nil {
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "pages.login.passkey.unavailable"))
		return
	}
	c.JSON(http.StatusOK, entity.Msg{Success: true, Obj: gin.H{"options": options, "token": token}})
}

func (a *IndexController) passkeyFinish(c *gin.Context) {
	ip := loginClientIp(c)
	if locked, wait := a.securityService.GuardCheck(ip); locked {
		c.JSON(http.StatusOK, entity.Msg{Success: false, Msg: I18nWeb(c, "pages.login.toasts.tooManyAttempts"),
			Obj: gin.H{"locked": true, "retryAfter": int(wait.Seconds()) + 1}})
		return
	}
	if err := a.passkeyService.FinishLogin(c.Request, c.Query("token")); err != nil {
		logger.Infof("passkey login failed from %s: %v", ip, err)
		obj := gin.H{}
		if a.securityService.GuardFail(ip) {
			_, wait := a.securityService.GuardCheck(ip)
			obj = gin.H{"locked": true, "retryAfter": int(wait.Seconds()) + 1}
		}
		c.JSON(http.StatusOK, entity.Msg{Success: false, Msg: I18nWeb(c, "pages.login.passkey.failed"), Obj: obj})
		return
	}
	user, err := a.userService.GetFirstUser()
	if err != nil || user == nil {
		pureJsonMsg(c, http.StatusOK, false, I18nWeb(c, "pages.login.passkey.failed"))
		return
	}
	a.securityService.GuardSuccess(ip)
	timeStr := time.Now().Format("2006-01-02 15:04:05")
	safeUser := template.HTMLEscapeString(user.Username)
	logger.Infof("%s logged in with a passkey from %s", safeUser, ip)
	a.tgbot.UserLoginNotify(safeUser, ip, timeStr, 1)
	service.Notify(service.EventLogin, ip, safeUser+"\n"+ip)
	if err := session.Start(c, user); err != nil {
		pureJsonMsg(c, http.StatusOK, false, err.Error())
		return
	}
	pureJsonMsg(c, http.StatusOK, true, I18nWeb(c, "pages.login.toasts.successLogin"))
}
