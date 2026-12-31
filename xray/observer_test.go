package xray

import (
	"fmt"
	"testing"
	"time"
)

func TestObserverMarkerClock(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		prefix string
		exact  bool
	}{
		{now.Format("2006/01/02 15:04:05.000000"), true},
		{now.Format("2006/01/02 15:04:05"), false},
		{now.Add(-time.Hour).Format("2006/01/02 15:04:05.000000"), false},
		{"", false},
	} {
		at, exact := markerTime([]byte(tc.prefix), now)
		if exact != tc.exact || at != now.UnixMilli() {
			t.Fatal("incorrect precision or fallback")
		}
	}
}

func TestObserverReadsBothStdoutModesOnce(t *testing.T) {
	old := OnStranger
	defer func() { OnStranger = old }()
	for _, quiet := range []bool{true, false} {
		n := 0
		OnStranger = func(addr, why string, at int64, precise bool) {
			if !precise || why != "authentication failed" || addr != "192.0.2.1:1010" {
				t.Error("wrong marker")
			}
			n++
		}
		cfg := &Config{Quiet: quiet, LogConfig: []byte(`{"loglevel":"info","access":"none"}`)}
		proc := NewProcess(cfg)
		if !proc.ObservesRejections() {
			t.Fatal("stdout unavailable")
		}
		line := fmt.Sprintf("%s [Info] REALITY: processed invalid connection from 192.0.2.1:1010: authentication failed\n", time.Now().Format("2006/01/02 15:04:05.000000"))
		for _, part := range []string{line[:37], line[37:]} {
			_, _ = proc.logWriter.Write([]byte(part))
		}
		if n != 1 {
			t.Errorf("quiet %v delivered %d", quiet, n)
		}
	}
	for _, raw := range []string{`{"loglevel":"none"}`, `{"loglevel":"info","error":"file.log"}`, `{"loglevel":"warning"}`} {
		if NewProcess(&Config{LogConfig: []byte(raw)}).ObservesRejections() {
			t.Error("unexpected reader")
		}
	}
}
