package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A text put into an expression of a page's template between single quotes
// must not hold one: the browser would read it as the end of the text, and the
// page stays empty.
func TestTextsInExpressionsHoldNoQuote(t *testing.T) {
	line := regexp.MustCompile(`(?m)^"([^"]+)" = "(.*)"$`)
	texts := map[string][]string{}
	files, _ := filepath.Glob("translation/*.toml")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		_, sb, _ := strings.Cut(string(b), "[sb]\n")
		for _, m := range line.FindAllStringSubmatch(sb, -1) {
			texts["sb."+m[1]] = append(texts["sb."+m[1]], m[2])
		}
	}
	if len(texts) < 100 {
		t.Fatal("no texts found")
	}
	script := regexp.MustCompile(`(?s)<script>.*?</script>`)
	used := regexp.MustCompile(`([^=])'\{\{ ?i18n "([^"]+)" ?\}\}'`)
	err := filepath.WalkDir("html", func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".html") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range used.FindAllStringSubmatch(script.ReplaceAllString(string(b), ""), -1) {
			for _, v := range texts[m[2]] {
				if strings.Contains(v, "'") {
					t.Errorf("%s: %s holds a quote: %s", p, m[2], v)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
