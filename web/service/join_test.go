package service

import (
	"errors"
	"testing"
)

func TestInviteRefusesWrongAddresses(t *testing.T) {
	cs := newClusterForTest(t)
	if err := cs.settingService.setString("tunnelEndpoint", "198.51.100.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Invite("new", "entry", "", "198.51.100.10"); !errors.Is(err, ErrPeerIsSelf) {
		t.Errorf("own address taken as the new server's: %v", err)
	}
	if _, err := cs.Invite("new", "entry", "203.0.113.20", ""); err == nil {
		t.Error("another server's address taken as this one's")
	}
	for _, ok := range []string{"panel.example.com", "10.8.0.1", "198.51.100.10"} {
		if foreignIP(ok, "198.51.100.10") {
			t.Errorf("%s may lead here", ok)
		}
	}
	if foreignIP("203.0.113.20", "") {
		t.Error("behind NAT nobody can tell")
	}
}

func TestUfwGreRules(t *testing.T) {
	out := `Status: active

     To                         Action      From
     --                         ------      ----
[ 1] 22/tcp                     ALLOW IN    Anywhere
[ 2] Anywhere                   ALLOW IN    203.0.113.5/gre            # shabah-inbound
[ 3] Anywhere                   ALLOW IN    203.0.113.6/gre            # shabah-inbound
[ 4] Anywhere                   ALLOW IN    203.0.113.7/gre
[ 5] 443                        ALLOW IN    Anywhere                   # shabah-inbound
[ 6] 443 on shb1                ALLOW IN    Anywhere                   # shabah-inbound
[ 7] 443 on shb2                ALLOW IN    Anywhere                   # shabah-inbound
[ 8] 443 (v6) on shb1           ALLOW IN    Anywhere (v6)              # shabah-inbound`
	have, stale := parseUfwRules(out, map[string]bool{"gre 203.0.113.5": true, "443": true, "443 on shb1": true})
	if !have["gre 203.0.113.5"] || !have["443"] || !have["443 on shb1"] || len(have) != 3 {
		t.Errorf("have %v", have)
	}
	if len(stale) != 2 || stale[0] != 3 || stale[1] != 7 {
		t.Errorf("only Shabah's own unused rule may go: %v", stale)
	}
}
