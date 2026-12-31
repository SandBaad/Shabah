package reachobserver

import (
	"encoding/json"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Optional compatibility output for the standalone I.1 collector. Local
// IPC only, never on by default. No raw lines or requested names.
type tapOutput struct {
	fd   int
	path string
	lost int64
}

func startTap(path string) *tapOutput {
	if path == "" {
		return nil
	}
	t := &tapOutput{fd: -1, path: path}
	if filepath.IsAbs(path) {
		fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
		if err == nil {
			t.fd = fd
		}
	}
	return t
}
func (t *tapOutput) close() {
	if t != nil && t.fd >= 0 {
		_ = unix.Close(t.fd)
	}
}
func (t *tapOutput) send(m Tap) {
	m.Drops = uint64(t.lost)
	data, err := json.Marshal(m)
	if t.fd < 0 || err != nil || unix.Sendto(t.fd, data, unix.MSG_DONTWAIT, &unix.SockaddrUnix{Name: t.path}) != nil {
		t.lost++
	}
}
func (t *tapOutput) heartbeat(active bool) {
	if active {
		t.send(Tap{})
	}
}
