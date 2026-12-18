package service

import "testing"

func TestParseUfwRules(t *testing.T) {
	out := `Status: active

     To                         Action      From
     --                         ------      ----
[ 1] 2222/tcp                   ALLOW IN    Anywhere
[ 2] 443                        ALLOW IN    Anywhere                   # shabah-inbound
[ 3] 8443                       ALLOW IN    Anywhere                   # shabah-inbound
[ 4] 20000:20010/udp            ALLOW IN    Anywhere                   # shabah-inbound
[ 5] 2222/tcp (v6)              ALLOW IN    Anywhere (v6)
[ 6] 443 (v6)                   ALLOW IN    Anywhere (v6)              # shabah-inbound
[ 7] 8443 (v6)                  ALLOW IN    Anywhere (v6)              # shabah-inbound
[ 8] 20000:20010/udp (v6)       ALLOW IN    Anywhere (v6)              # shabah-inbound
`
	have, stale := parseUfwRules(out, map[string]bool{"443": true, "20000:20010/udp": true})
	if !have["443"] || !have["20000:20010/udp"] || len(have) != 2 {
		t.Fatalf("have = %v", have)
	}
	if len(stale) != 2 || stale[0] != 3 || stale[1] != 7 {
		t.Fatalf("stale = %v, want [3 7] (8443 only; hand-made 2222 untouched)", stale)
	}
}
