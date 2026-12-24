package web

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/alireza0/x-ui/config"
)

// A stranger who finds the login page must not learn which panel or release it is.
func TestLoginPageTellsNothing(t *testing.T) {
	for _, f := range []string{"html/login.html", "html/common/head.html", "html/common/js.html"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		// what is written only for the other pages
		s := regexp.MustCompile(`\{\{ if ne \.title "pages\.login\.title" \}\}.*?\{\{ end \}\}`).ReplaceAllString(string(b), "")
		s = strings.ToLower(s)
		for _, word := range []string{"shabah", "شبح", "x-ui", "github", ".cur_ver", ".host"} {
			if strings.Contains(s, word) {
				t.Errorf("%s shows %q", f, word)
			}
		}
	}
	a, b := assetVersion([]byte("one"), config.GetVersion()), assetVersion([]byte("two"), config.GetVersion())
	if a == b || a == assetVersion([]byte("one"), "0.0.1") {
		t.Error("the asset version must differ per panel and per release")
	}
}
