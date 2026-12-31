package xray

import (
	"strings"
	"testing"
)

func TestQuietKeepsOnlyWhatWasAskedFor(t *testing.T) {
	var got []string
	OnStranger = func(a, r string, _ int64, _ bool) { got = append(got, a+"|"+r) }
	defer func() { OnStranger = nil }()
	lw := &LogWriter{quiet: true}
	text := "2026/01/02 10:00:00.000001 [Info] [7] proxy/vless: tunnelling request to tcp:private.example:443\n" +
		"2026/01/02 10:00:00.000002 [Info] transport/internet/tcp: REALITY: processed invalid connection from 5.1.2.3:4000: authentication failed or validation criteria not met\n" +
		"2026/01/02 10:00:00.000003 [Warning] core: Xray started\nFailed to start: something\n"
	if out := string(lw.sift([]byte(text[:90]))); out != "" {
		t.Fatalf("half a line: %q", out)
	}
	out := string(lw.sift([]byte(text[90:])))
	if strings.Contains(out, "private.example") || !strings.Contains(out, "Xray started") || !strings.Contains(out, "Failed to start") {
		t.Fatalf("%q", out)
	}
	if len(got) != 1 || got[0] != "5.1.2.3:4000|authentication failed or validation criteria not met" {
		t.Fatal(got)
	}
	if n, err := lw.Write([]byte(text)); n != len(text) || err != nil || lw.LastLine() != "Failed to start: something" {
		t.Fatal(n, err, lw.LastLine())
	}
}
