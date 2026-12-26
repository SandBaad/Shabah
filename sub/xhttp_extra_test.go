package sub

import (
	"encoding/json"
	"strings"
	"testing"
)

// settings beside path and mode, as 3x-ui writes them, have to reach clients:
// a server with its own padding turns away everybody who does not know it
func TestXhttpSettingsReachTheClient(t *testing.T) {
	get := func(s string) string {
		var m map[string]interface{}
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(buildXhttpExtraForShare(m))
		return string(b)
	}
	got := get(`{"path":"/a","mode":"auto","xPaddingBytes":"200-700","scMaxEachPostBytes":"1000000","scMaxBufferedPosts":30,"noSSEHeader":true,"sessionKey":"k","xPaddingKey":"unused","xmux":{"maxConcurrency":"8"},"headers":{"Host":"h","X-A":"b"}}`)
	for _, want := range []string{`"xPaddingBytes":"200-700"`, `"sessionIDKey":"k"`, `"maxConcurrency":"8"`, `"X-A":"b"`} {
		if !strings.Contains(got, want) {
			t.Error("missing", want, "in", got)
		}
	}
	for _, no := range []string{"scMax", "noSSE", "unused", "Host", "path"} {
		if strings.Contains(got, no) {
			t.Error(no, "does not belong in", got)
		}
	}
	if s := get(`{"path":"/a","mode":"auto"}`); s != "null" {
		t.Error("nothing to say, but:", s)
	}
	if s := get(`{"xPaddingBytes":"1-2","extra":{"xPaddingBytes":"3-4"}}`); s != `{"xPaddingBytes":"3-4"}` {
		t.Error("extra goes first, as in the core:", s)
	}
}
