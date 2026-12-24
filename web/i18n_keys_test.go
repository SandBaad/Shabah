package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

// A page that asks for a missing translation shows nothing at all.
func TestPagesUseKnownTranslations(t *testing.T) {
	use := regexp.MustCompile(`i18n\s+"([^"]+)"`)
	for _, lang := range []string{"en_US", "fa_IR"} {
		raw, err := fs.ReadFile(i18nFS, "translation/translate."+lang+".toml")
		if err != nil {
			t.Fatal(err)
		}
		var tree map[string]any
		if err := toml.Unmarshal(raw, &tree); err != nil {
			t.Fatal(err)
		}
		has := func(key string) bool {
			var cur any = tree
			for _, part := range strings.Split(key, ".") {
				m, ok := cur.(map[string]any)
				if !ok {
					return false
				}
				if cur, ok = m[part]; !ok {
					return false
				}
			}
			s, ok := cur.(string)
			return ok && s != ""
		}
		_ = fs.WalkDir(htmlFS, "html", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, _ := fs.ReadFile(htmlFS, p)
			for _, m := range use.FindAllStringSubmatch(string(b), -1) {
				if !has(m[1]) {
					t.Errorf("%s: %s has no %s text", p, m[1], lang)
				}
			}
			return nil
		})
	}
}
