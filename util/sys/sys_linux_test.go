package sys

import (
	"os"
	"path/filepath"
	"testing"

	_ "github.com/shirou/gopsutil/v4/host" // HostProc is taken from it
)

func TestOnlyOpenConnectionsCount(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOST_PROC", dir)
	if err := os.MkdirAll(filepath.Join(dir, "net"), 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, "net", name), []byte("  sl  local_address rem_address   st tx_queue\n"+text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("tcp", `   0: 00000000:01BB 00000000:0000 0A 00000000:00000000
   1: 0A0200C0:01BB 077100CB:C001 01 00000000:00000000
   2: 0A0200C0:01BB 087100CB:C002 06 00000000:00000000
   3: 0100007F:9B9B 0100007F:C003 01 00000000:00000000
   4: 0200D50A:24E3 0709417F:C004 01 00000000:00000000
`)
	put("tcp6", `   0: 0000000000000000FFFF00000A0200C0:01BB 0000000000000000FFFF0000097100CB:C005 01 00000000:00000000
   1: 0000000000000000FFFF00000100007F:01BB 0000000000000000FFFF00000100007F:C006 01 00000000:00000000
   2: 00000000000000000000000001000000:01BB 00000000000000000000000001000000:C007 01 00000000:00000000
`)
	put("udp", `   0: 00000000:0035 00000000:0000 07 00000000:00000000
   1: 00000000:A1B2 00000000:0000 07 00000000:00000000
   2: 3500007F:0035 00000000:0000 07 00000000:00000000
   3: 0A0200C0:0400 08080808:0035 01 00000000:00000000
`)
	if n, err := GetTCPCount(); err != nil || n != 2 {
		t.Fatalf("TCP: %d, %v", n, err)
	}
	if n, err := GetUDPCount(); err != nil || n != 2 { // no udp6 file: no IPv6 here
		t.Fatalf("UDP: %d, %v", n, err)
	}
}

func TestMemoryOf(t *testing.T) {
	if m := MemoryOf(os.Getpid()); m < 1<<20 || m > 4<<30 {
		t.Fatalf("this process uses %d bytes?", m)
	}
	if MemoryOf(1<<30) != 0 {
		t.Fatal("memory of nobody")
	}
}
