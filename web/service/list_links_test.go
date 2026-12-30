package service

import (
	"strings"
	"testing"
)

func TestLinksOfTheLists(t *testing.T) {
	newTestDB(t)
	def := defaultLinks("ads")
	if len(def) != 2 || len(defaultLinks("world")) != 2 || defaultLinks("nope") != nil {
		t.Fatal("defaults:", def)
	}
	set := func(key string, l ...string) error {
		defer func() { // no downloads in tests
			for _, c := range coreLists {
				c.mu.Lock()
				c.busy = true
				c.mu.Unlock()
			}
		}()
		return SetListLinks(key, l)
	}
	for _, c := range coreLists {
		c.busy = true
		defer func() { c.busy = false }()
	}
	for _, bad := range []string{"http://example.com/a.txt", "file:///etc/passwd", "https://", "https://a:b@example.com/x", "x"} {
		if set("ads", bad) == nil {
			t.Error("taken:", bad)
		}
	}
	must(t, set("ads", def[0], " https://example.com/mine.txt ", "", "https://example.com/mine.txt"))
	l := linksOf("ads")
	if len(l) != 2 || l[0].Own || !l[1].Own || l[1].URL != "https://example.com/mine.txt" {
		t.Error(l)
	}
	src, own := AdFilter.from()
	if len(src) != 2 || !own || len(src[0].urls) != 2 || src[1].min != 1 {
		t.Error("sources:", src, own)
	}
	if set("world", "https://example.com/one.dat") == nil {
		t.Error("one of two core files is missing")
	}
	w := defaultLinks("world")
	must(t, set("world", w[0], "https://example.com/ip.dat"))
	if u, own := WorldList.where(0); own || len(u) != 2 {
		t.Error("the default lost its second place", u)
	}
	if u, own := WorldList.where(1); !own || u[0] != "https://example.com/ip.dat" {
		t.Error(u, own)
	}
	must(t, set("ads"))
	must(t, set("world", w...))
	if v, _ := (&SettingService{}).getString("listLinks"); v != "" {
		t.Error("the way back leaves something:", v)
	}
	many := strings.Split(strings.Repeat("https://example.com/x ", 30), " ")
	for i := range many {
		if many[i] != "" {
			many[i] += strings.Repeat("y", i)
		}
	}
	if set("ads", many...) == nil {
		t.Error("too many")
	}
}
