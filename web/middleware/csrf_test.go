package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestSameOriginGuard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(SameOriginGuard("/p/"))
	r.POST("/p/xui/nodes/remove", func(c *gin.Context) { c.Status(200) })
	r.POST("/p/xui/API/inbounds/list", func(c *gin.Context) { c.Status(200) })
	r.GET("/p/xui/", func(c *gin.Context) { c.Status(200) })

	cases := []struct {
		name, method, path, origin, xrw string
		want                            int
	}{
		{"panel page request", "POST", "/p/xui/nodes/remove", "http://panel.test:2053", "XMLHttpRequest", 200},
		{"no origin header (same-origin fetch in some browsers)", "POST", "/p/xui/nodes/remove", "", "XMLHttpRequest", 200},
		{"plain form from another site", "POST", "/p/xui/nodes/remove", "https://evil.example", "", 403},
		{"other site even with header", "POST", "/p/xui/nodes/remove", "https://evil.example", "XMLHttpRequest", 403},
		{"same host, other port", "POST", "/p/xui/nodes/remove", "http://panel.test:9999", "XMLHttpRequest", 403},
		{"form without header", "POST", "/p/xui/nodes/remove", "", "", 403},
		{"script using the API", "POST", "/p/xui/API/inbounds/list", "", "", 200},
		{"API from another site", "POST", "/p/xui/API/inbounds/list", "https://evil.example", "", 403},
		{"reading is allowed", "GET", "/p/xui/", "https://evil.example", "", 200},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Host = "panel.test:2053"
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if tc.xrw != "" {
			req.Header.Set("X-Requested-With", tc.xrw)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s: got %d want %d", tc.name, w.Code, tc.want)
		}
	}
	_ = http.StatusOK
}
