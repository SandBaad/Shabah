package service

import (
	"testing"

	"github.com/alireza0/x-ui/database/model"
)

const ufwVerbose = `Status: active
Logging: on (low)
Default: deny (incoming), allow (outgoing), disabled (routed)
New profiles: skip

To                         Action      From
--                         ------      ----
22/tcp                     ALLOW IN    Anywhere
80,443/tcp (Nginx Full)    ALLOW IN    Anywhere
8443/tcp                   ALLOW IN    203.0.113.0/24             # only them
9000:9100/udp              ALLOW IN    Anywhere
7000                       DENY IN     Anywhere
7001                       ALLOW OUT   Anywhere
7100 on shb1               ALLOW IN    Anywhere                   # shabah-inbound
6000                       ALLOW IN    Anywhere                   # shabah-inbound
Anywhere                   ALLOW IN    192.0.2.9                  # the owner
Anywhere                   ALLOW IN    198.51.100.4/gre           # shabah-inbound
2222/tcp (v6)              ALLOW IN    Anywhere (v6)
`

func TestUfwLets(t *testing.T) {
	for _, c := range []struct {
		spec, need string
		want       bool
	}{
		{"22", "tcp", true}, {"22", "", false}, {"443", "tcp", true}, {"443", "udp", false}, {"80/tcp", "", true},
		{"8443", "tcp", true}, {"9050", "udp", true}, {"9050:9060/udp", "", true}, {"9050:9200/udp", "", false},
		{"7000", "tcp", false}, {"7001", "tcp", false}, {"7100", "tcp", false}, {"7100 on shb1", "", true}, {"7100 on shb2", "", false},
		{"6000", "", true}, {"6001", "tcp", false}, {"2222", "tcp", false}, {"gre 198.51.100.4", "", true}, {"gre 198.51.100.5", "", false},
	} {
		if got := ufwLets(ufwVerbose, c.spec, c.need); got != c.want {
			t.Errorf("%s (%s): %v", c.spec, c.need, got)
		}
	}
}

func TestFwPorts(t *testing.T) {
	in := &model.Inbound{Enable: true, Port: 443, Protocol: model.VLESS, StreamSettings: `{"network":"tcp"}`, ExtraPorts: "8443, 2000-2010"}
	if got := fwPorts(in, nil); len(got) != 4 || got[0] != "443" || got[1] != "8443" || got[2] != "2000:2010/udp" {
		t.Errorf("%v", got)
	}
	for _, x := range []model.Inbound{
		{Enable: false, Port: 1}, {Enable: true, Port: 1, Listen: "127.0.0.1"}, {Enable: true, Port: 1, Listen: "/run/x.sock"},
		{Enable: true, Port: 1, StreamSettings: `{"network":"xdrive"}`},
	} {
		if got := fwPorts(&x, nil); len(got) != 0 {
			t.Errorf("%+v needs no port, got %v", x, got)
		}
	}
}
