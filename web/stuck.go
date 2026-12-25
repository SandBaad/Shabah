package web

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/alireza0/x-ui/config"
	"github.com/alireza0/x-ui/logger"

	"github.com/gin-gonic/gin"
)

const stuckAfter = 20 * time.Second

var stuckLast atomic.Int64

// watchStuck writes down where the whole panel stands when a request gets no
// answer for long, because a restart, which helps, also wipes the traces.
func watchStuck(after time.Duration, file string) gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if strings.HasSuffix(path, "/xui/live") { // open on purpose
			c.Next()
			return
		}
		name := c.Request.Method + " " + path[strings.LastIndexByte(path, '/')+1:]
		t := time.AfterFunc(after, func() {
			last := stuckLast.Load()
			if now := time.Now().Unix(); now-last < 600 || !stuckLast.CompareAndSwap(last, now) {
				return
			}
			buf := make([]byte, 1<<20)
			buf = buf[:runtime.Stack(buf, true)]
			head := fmt.Sprintf("%s\nversion %s: no answer to %q for %s\n\n", time.Now().Format("2006-01-02 15:04:05"), config.GetVersion(), name, after)
			_ = os.WriteFile(file, append([]byte(head), buf...), 0o600)
			logger.Warningf("no answer to %q for %s; what the panel was doing is in %s", name, after, file)
		})
		defer t.Stop()
		c.Next()
	}
}

func stuckFile() string { return filepath.Join(config.GetDBFolderPath(), "stuck.txt") }
