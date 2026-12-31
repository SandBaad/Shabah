package web

import (
	"encoding/json"
	"net/http"
	"testing"

	obs "github.com/alireza0/x-ui/internal/reachobserver"
)

func TestObserverAdminOnly(t *testing.T) {
	p := newPanel(t)
	b := p.browser()
	if a := b.post("xui/reach/observer"); a.Success || a.Status != http.StatusUnauthorized {
		t.Fatalf("anonymous status %d", a.Status)
	}
	if !b.login("first-password") {
		t.Fatal("test login")
	}
	a := b.post("xui/reach/observer")
	var result obs.Status
	if !a.Success || a.Status != 200 || json.Unmarshal(a.Obj, &result) != nil || result.Reader != "disabled" {
		t.Errorf("authenticated view failed %d", a.Status)
	}
}
