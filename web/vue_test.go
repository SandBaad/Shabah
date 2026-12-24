package web

import (
	"strings"
	"testing"
)

// Our copy of Vue reads large forms in a time that grows with their size, not
// with its square. Without the script accelerator (Lockdown Mode on an iPhone)
// the original held the Inbounds page up for 12 seconds. A newer Vue 2 needs
// the same change: see atStart in vue.min.js.
func TestVueReadsLargeFormsQuickly(t *testing.T) {
	b, err := assetsFS.ReadFile("assets/vue/vue.min.js")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "=atStart("); n != 8 {
		t.Fatalf("%d of 8 patterns are held to the start", n)
	}
}
