package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/web/session"

	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
)

// A login made under the old cookie name survives the update.
func TestOldLoginIsKept(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	store := cookie.NewStore([]byte("secret"))
	site := func(name string) *gin.Engine {
		e := gin.New()
		e.Use(sessions.Sessions(name, store))
		if name != oldCookie {
			e.Use(keepOldLogin(store, "/"))
		}
		e.GET("/in", func(c *gin.Context) { _ = session.SetLoginUser(c, &model.User{Id: 7, Username: "a"}) })
		e.GET("/who", func(c *gin.Context) {
			if u := session.GetLoginUser(c); u == nil || u.Id != 7 {
				c.Status(http.StatusUnauthorized)
			}
		})
		return e
	}
	get := func(e *gin.Engine, path string, cookies []*http.Cookie) *http.Response {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		return w.Result()
	}
	before := get(site(oldCookie), "/in", nil).Cookies()
	e := site("session")
	r := get(e, "/who", before)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("logged out by the update: %d", r.StatusCode)
	}
	var now []*http.Cookie
	for _, c := range r.Cookies() {
		if c.Name == "session" {
			now = append(now, c)
		} else if c.Name != oldCookie || c.MaxAge >= 0 {
			t.Errorf("unexpected cookie %v", c)
		}
	}
	if s := get(e, "/who", now).StatusCode; s != http.StatusOK {
		t.Errorf("the moved login does not work: %d", s)
	}
	if s := get(e, "/who", []*http.Cookie{{Name: oldCookie, Value: "forged"}}).StatusCode; s != http.StatusUnauthorized {
		t.Errorf("a forged cookie got in: %d", s)
	}
}
