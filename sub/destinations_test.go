package sub

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/alireza0/x-ui/database/model"
)

// Every destination of an inbound gives the same config next to others as alone.
func TestDestinationsDoNotTouchEachOther(t *testing.T) {
	const stream = `{"network":"tcp","security":"tls","tcpSettings":{"header":{"type":"none"}},"tlsSettings":{"serverName":"own.example","alpn":["h2"]},"finalmask":{"udp":[{"type":"salamander","settings":{"password":"abcd"}}]},"externalProxy":`
	all := []string{
		`{"dest":"a.example","port":443,"forceTls":"none"}`,
		`{"dest":"b.example","port":8443,"forceTls":"same","sni":"other.example","utls":"chrome","alpn":["http/1.1"]}`,
		`{"dest":"c.example","port":2053,"forceTls":"same","fragment":{"packets":"tlshello","length":"100-200","delay":"1"}}`,
		`{"dest":"d.example","port":2083,"forceTls":"tls"}`,
		`{"dest":"e.example","port":2087,"forceTls":"same"}`,
	}
	svc := NewSubJsonService("", "", testService())
	ask := func(list string) (out []any) {
		in := inboundFor(model.VLESS, `{"decryption":"none","clients":[]}`, stream+"["+list+"]}")
		port, listen := in.Port, in.Listen
		for _, raw := range svc.getConfig(in, model.Client{Email: "x"}, "example.org") {
			var v map[string]any
			if err := json.Unmarshal(raw, &v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v["outbounds"].([]any)[0])
		}
		if in.Port != port || in.Listen != listen {
			t.Error("the inbound itself was changed")
		}
		return out
	}
	alone := map[string]any{}
	for _, d := range all {
		alone[d] = ask(d)[0]
	}
	for _, a := range all {
		for _, b := range all {
			for _, c := range all {
				for i, got := range ask(a + "," + b + "," + c) {
					if want := alone[[]string{a, b, c}[i]]; !reflect.DeepEqual(got, want) {
						t.Fatalf("%s after others:\n got %v\nwant %v", []string{a, b, c}[i], got, want)
					}
				}
			}
		}
	}
	mask := alone[all[2]].(map[string]any)["streamSettings"].(map[string]any)["finalmask"].(map[string]any)
	if mask["udp"] == nil || mask["tcp"] == nil {
		t.Error("a mask is missing:", mask)
	}
}
