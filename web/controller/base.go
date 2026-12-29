package controller

import (
	"net/http"

	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/web/entity"
	"github.com/alireza0/x-ui/web/locale"
	"github.com/alireza0/x-ui/web/service"
	"github.com/alireza0/x-ui/web/session"

	"github.com/gin-gonic/gin"
)

type BaseController struct{}

func (a *BaseController) checkLogin(c *gin.Context) {
	user, err := session.Look(c)
	if err != nil {
		// the database is busy: that ends nobody's login
		c.Header("Retry-After", "3")
		pureJsonMsg(c, http.StatusServiceUnavailable, false, I18nWeb(c, "sb.busy"))
		c.Abort()
		return
	}
	if user == nil {
		if isAjax(c) {
			pureJsonMsg(c, http.StatusUnauthorized, false, I18nWeb(c, "pages.login.loginAgain"))
		} else {
			c.Redirect(http.StatusTemporaryRedirect, c.GetString("base_path"))
		}
		c.Abort()
	} else {
		c.Next()
	}
}

// freshOnly guards what a borrowed browser must not be able to change: the
// password has to have been given a moment ago. The page asks for it and sends
// the request again.
func freshOnly(h gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !session.Fresh(c) {
			c.JSON(http.StatusOK, entity.Msg{Success: false, Obj: gin.H{"confirmLogin": true, "twoFactor": (&service.SecurityService{}).TwoFactorEnabled()}})
			return
		}
		h(c)
	}
}

func I18nWeb(c *gin.Context, name string, params ...string) string {
	anyfunc, funcExists := c.Get("I18n")
	if !funcExists {
		logger.Warning("I18n function not exists in gin context!")
		return ""
	}
	i18nFunc, _ := anyfunc.(func(i18nType locale.I18nType, key string, keyParams ...string) string)
	msg := i18nFunc(locale.Web, name, params...)
	return msg
}
