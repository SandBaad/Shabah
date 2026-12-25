package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestStuckRequestLeavesTraces(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	file := filepath.Join(t.TempDir(), "stuck.txt")
	e := gin.New()
	e.Use(watchStuck(40*time.Millisecond, file))
	wait := func(c *gin.Context) { time.Sleep(200 * time.Millisecond); c.Status(200) }
	e.GET("/secret/xui/live", wait)
	e.GET("/secret/fast", func(c *gin.Context) { c.Status(200) })
	e.POST("/secret/login", wait)
	ask := func(method, path string) {
		e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, path, nil))
	}
	stuckLast.Store(0)
	ask(http.MethodGet, "/secret/xui/live")
	ask(http.MethodGet, "/secret/fast")
	time.Sleep(60 * time.Millisecond)
	if _, err := os.Stat(file); err == nil {
		t.Fatal("a fast answer, or the open line for live numbers, was taken for a stuck one")
	}
	ask(http.MethodPost, "/secret/login")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); !strings.Contains(s, "POST login") || !strings.Contains(s, "goroutine ") || strings.Contains(s, "/secret/") {
		t.Fatalf("not what helps, or the panel's secret path is in it: %.300s", s)
	}
	if st, _ := os.Stat(file); st.Mode().Perm() != 0o600 {
		t.Fatalf("others may read it: %v", st.Mode())
	}
}
