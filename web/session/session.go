// Package session keeps who is logged in to the panel. The browser gets a
// random token and nothing else; what it stands for is in the database, which
// has only its hash. So a login can be ended here, whatever the browser keeps.
package session

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	cookieName = "shabah_login"
	longest    = 30 * 24 * time.Hour // without a time limit in the settings
	freshFor   = 10 * time.Minute
	most       = 5000 // scripts log in again and again

	seenKey = "login"
	ageKey  = "login_max_age"
)

// oldCookies are the names from before 1.26.1. Those cookies held the
// password; they open nothing any more and are taken back from the browser.
var oldCookies = []string{"session", "shabah"}

type seen struct {
	user *model.User
	row  model.AdminSession
	err  error
}

func hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Setup is a middleware: maxAge is the time limit from the settings, 0 for none.
func Setup(maxAge time.Duration) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(ageKey, maxAge)
		for _, name := range oldCookies {
			if _, err := c.Request.Cookie(name); err == nil {
				http.SetCookie(c.Writer, &http.Cookie{Name: name, Path: path(c), MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
			}
		}
		c.Next()
	}
}

func path(c *gin.Context) string {
	if p := c.GetString("base_path"); p != "" {
		return p
	}
	return "/"
}

// overTLS: the browser came in with HTTPS, here or at a proxy on this server.
func overTLS(c *gin.Context) bool {
	if c.Request.TLS != nil {
		return true
	}
	host, _, _ := net.SplitHostPort(c.Request.RemoteAddr)
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback() && strings.EqualFold(strings.TrimSpace(c.GetHeader("X-Forwarded-Proto")), "https")
}

func setCookie(c *gin.Context, value string, age int) {
	http.SetCookie(c.Writer, &http.Cookie{Name: cookieName, Value: value, Path: path(c), MaxAge: age,
		HttpOnly: true, Secure: overTLS(c), SameSite: http.SameSiteLaxMode})
}

// Start logs the user in with a new token. A login this browser had ends.
func Start(c *gin.Context, user *model.User) error {
	if database.Restoring() {
		return database.ErrRestoring
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	limit := c.GetDuration(ageKey)
	keep := limit
	if keep <= 0 || keep > longest {
		keep = longest
	}
	now := time.Now()
	row := model.AdminSession{Hash: hash(token), UserId: user.Id, CreatedAt: now.Unix(), FreshAt: now.Unix(), ExpiresAt: now.Add(keep).Unix()}
	err := database.GetDB().Transaction(func(tx *gorm.DB) error {
		gone := tx.Where("expires_at <= ?", now.Unix())
		if old, err := c.Request.Cookie(cookieName); err == nil {
			gone = gone.Or("hash = ?", hash(old.Value))
		}
		if err := gone.Delete(&model.AdminSession{}).Error; err != nil {
			return err
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		return tx.Exec("DELETE FROM admin_sessions WHERE hash NOT IN (SELECT hash FROM admin_sessions ORDER BY created_at DESC, rowid DESC LIMIT ?)", most).Error
	})
	if err != nil {
		return err
	}
	age := 0 // until the browser is closed
	if limit > 0 {
		age = int(keep.Seconds())
	}
	setCookie(c, token, age)
	c.Set(seenKey, &seen{user: user, row: row})
	return nil
}

// Look finds out who is logged in: nobody and no error for nobody. An error
// means the database did not answer, which says nothing about the login.
func Look(c *gin.Context) (*model.User, error) {
	s := look(c)
	return s.user, s.err
}

func look(c *gin.Context) *seen {
	if v, ok := c.Get(seenKey); ok {
		return v.(*seen)
	}
	s := &seen{}
	c.Set(seenKey, s)
	if k, err := c.Request.Cookie(cookieName); err == nil && k.Value != "" {
		s.row, s.user, s.err = find(hash(k.Value))
	}
	return s
}

func find(h string) (row model.AdminSession, user *model.User, err error) {
	if database.Restoring() {
		return row, nil, database.ErrRestoring
	}
	db := database.GetDB()
	var rows []model.AdminSession
	if err := db.Where("hash = ? AND expires_at > ?", h, time.Now().Unix()).Limit(1).Find(&rows).Error; err != nil || len(rows) == 0 {
		return row, nil, err
	}
	var users []model.User
	if err := db.Where("id = ?", rows[0].UserId).Limit(1).Find(&users).Error; err != nil || len(users) == 0 {
		return row, nil, err
	}
	return rows[0], &users[0], nil
}

func GetLoginUser(c *gin.Context) *model.User { return look(c).user }

func IsLogin(c *gin.Context) bool { return GetLoginUser(c) != nil }

// Still asks the database again, for requests that stay open.
func Still(c *gin.Context) bool {
	s := look(c)
	if s.user == nil {
		return false
	}
	_, user, err := find(s.row.Hash)
	return err != nil || user != nil
}

// Fresh: the password (or a passkey) was given a moment ago, in this login.
func Fresh(c *gin.Context) bool {
	s := look(c)
	return s.user != nil && time.Now().Unix()-s.row.FreshAt < int64(freshFor.Seconds())
}

// Refresh is called after the password was given once more.
func Refresh(c *gin.Context) error {
	s := look(c)
	if s.user == nil {
		return nil
	}
	s.row.FreshAt = time.Now().Unix()
	return database.GetDB().Model(&model.AdminSession{}).Where("hash = ?", s.row.Hash).Update("fresh_at", s.row.FreshAt).Error
}

// End logs this browser out. Its token is worth nothing afterwards.
func End(c *gin.Context) error {
	var err error
	if k, e := c.Request.Cookie(cookieName); e == nil {
		err = database.GetDB().Where("hash = ?", hash(k.Value)).Delete(&model.AdminSession{}).Error
	}
	c.Set(seenKey, &seen{})
	setCookie(c, "", -1)
	return err
}

// EndAll logs everybody out.
func EndAll(tx *gorm.DB) error { return tx.Where("1 = 1").Delete(&model.AdminSession{}).Error }
