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

func TestParseUfwRulesRespectsAdminRules(t *testing.T) {
	out := `Status: active

[ 1] 2083/tcp                   ALLOW IN    Anywhere                   # admin relay
[ 2] 9443 (v6)                  ALLOW IN    Anywhere (v6)              # shabah-inbound
[ 3] 7000                       ALLOW IN    Anywhere                   # shabah-inbound
`
	have, stale := parseUfwRules(out, map[string]bool{"2083/tcp": true, "9443": true})
	if !have["2083/tcp"] {
		t.Fatal("a matching rule the admin added must count as present (and keep its comment)")
	}
	if have["9443"] {
		t.Fatal("an IPv6-only rule must not count as the IPv4 rule")
	}
	if len(stale) != 1 || stale[0] != 3 {
		t.Fatalf("stale = %v, want only Shabah's own unused rule [3]", stale)
	}
}

func TestUfwCmdRunsUfw(t *testing.T) {
	c := ufwCmd("status")
	if len(c.Args) != 2 || c.Args[0] != "ufw" || c.Args[1] != "status" {
		t.Fatalf("args = %v", c.Args)
	}
	found := false
	for _, e := range c.Env {
		if e == "LC_ALL=C" {
			found = true
		}
	}
	if !found {
		t.Fatal("ufw must run with a fixed locale")
	}
}
