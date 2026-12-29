package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/alireza0/x-ui/web/global"
	"github.com/alireza0/x-ui/web/service"
	"github.com/alireza0/x-ui/web/session"

	"github.com/gin-gonic/gin"
)

// LiveController pushes who is online to open pages, so nobody has to wait for
// the next refresh.
type LiveController struct{ BaseController }

func NewLiveController(g *gin.RouterGroup) *LiveController {
	a := &LiveController{}
	g.GET("/live", a.live)
	return a
}

func (a *LiveController) live(c *gin.Context) {
	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // nginx must pass every line on at once
	c.Writer.WriteHeader(http.StatusOK)
	send := func(text string) bool {
		_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(15 * time.Second))
		if _, err := fmt.Fprint(c.Writer, text); err != nil {
			return false
		}
		c.Writer.Flush()
		return true
	}
	// the page connects again after this, which checks the login again
	end := time.NewTimer(5 * time.Minute)
	defer end.Stop()
	beat := time.NewTicker(15 * time.Second)
	defer beat.Stop()
	pulse := time.NewTicker(2 * time.Second)
	defer pulse.Stop()
	service.SpeedsNow()          // starts the measuring
	var stopping <-chan struct{} // the panel is about to restart
	if w := global.GetWebServer(); w != nil {
		stopping = w.GetCtx().Done()
	}
	speeds := ""
	if !send("retry: 1500\n\n") {
		return
	}
	for {
		changed := service.OnlineChanged() // before reading, so nothing is missed
		b, err := json.Marshal(service.OnlineNow())
		if err != nil || !send("data: "+string(b)+"\n\n") {
			return
		}
	wait:
		for {
			select {
			case <-changed:
				break wait
			case <-beat.C:
				if !session.Still(c) || !send(": \n\n") { // logged out meanwhile
					return
				}
			case <-pulse.C:
				if b, err := json.Marshal(service.SpeedsNow()); err == nil && string(b) != speeds {
					speeds = string(b)
					if !send("event: speed\ndata: " + speeds + "\n\n") {
						return
					}
				}
			case <-end.C:
				return
			case <-stopping:
				return
			case <-c.Request.Context().Done():
				return
			}
		}
	}
}
