package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// portHolder is the name of the program that listens on a port of this
// server, or "" when that cannot be told.
func portHolder(port int) string {
	want := fmt.Sprintf(":%04X", port)
	socks := map[string]bool{}
	for _, f := range []string{"tcp", "tcp6", "udp", "udp6"} {
		b, err := os.ReadFile("/proc/net/" + f)
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(b), "\n") {
			c := strings.Fields(l)
			if len(c) > 9 && strings.HasSuffix(c[1], want) && (c[3] == "0A" || strings.HasPrefix(f, "udp")) {
				socks["socket:["+c[9]+"]"] = true
			}
		}
	}
	if len(socks) == 0 {
		return ""
	}
	fds, _ := filepath.Glob("/proc/[0-9]*/fd/*")
	for _, fd := range fds {
		if to, err := os.Readlink(fd); err == nil && socks[to] {
			b, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(fd)), "comm"))
			if err == nil {
				return clean(string(b), 32)
			}
		}
	}
	return ""
}
