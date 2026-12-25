package web

import (
	"html/template"
	"io"
	"path"
	"testing"
)

// Every page has to survive html/template's escaping. An error there is only
// found while rendering and gives the browser an empty page.
func TestEveryPageRenders(t *testing.T) {
	tpl, err := (&Server{}).getHtmlTemplate(template.FuncMap{"i18n": func(key string, _ ...string) (string, error) { return key, nil }})
	if err != nil {
		t.Fatal(err)
	}
	for _, page := range []string{"login", "index", "inbounds", "clients", "outbounds", "routing_rules", "xray", "nodes", "reach", "settings", "api_docs"} {
		if err := tpl.ExecuteTemplate(io.Discard, path.Base(page+".html"), map[string]any{
			"title": "t", "base_path": "/p/", "request_uri": "/p/xui/", "host": "h", "cur_ver": "1", "asset_ver": "a", "lang": "en", "iplimitSupported": true,
		}); err != nil {
			t.Errorf("%s: %v", page, err)
		}
	}
}
