package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The template engine escapes the slashes of an address that is put into a
// bound attribute, and the link then leads nowhere.
func TestBoundLinks(t *testing.T) {
	bad := regexp.MustCompile(`:(href|src|action)="[^"]*\{\{[^"]*"`)
	n := 0
	_ = filepath.Walk("html", func(p string, _ os.FileInfo, _ error) error {
		if strings.HasSuffix(p, ".html") {
			b, _ := os.ReadFile(p)
			n++
			for _, m := range bad.FindAllString(string(b), -1) {
				t.Errorf("%s: %s", p, m)
			}
		}
		return nil
	})
	if n < 10 {
		t.Fatalf("only %d pages seen", n)
	}
}
