package reachobserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/alireza0/x-ui/internal/reachobserver/wire"
	"golang.org/x/sys/unix"
)

var errSensor = errors.New("sensor unavailable")

// sensorUID is used where nobody made the account shabah-sensor. It is one of
// the numbers systemd hands out for a single service, and owns nothing.
const sensorUID = 61987

// Sensor starts only when the admin wants it. The panel never opens
// an AF_PACKET socket. The child has a dedicated UID and no inherited
// application environment, terminal, database handles or credentials.
// listen is the interface, a space and the endpoints with commas between.
func Sensor(listen string) func(context.Context, func(wire.Message)) error {
	device, list, _ := strings.Cut(listen, " ")
	locals := map[string]bool{}
	for _, a := range strings.Split(list, ",") {
		locals[a] = true
	}
	return func(ctx context.Context, emit func(wire.Message)) error {
		panel, e := os.Executable()
		if e != nil || os.Geteuid() != 0 {
			return errSensor
		}
		bin := filepath.Join(filepath.Dir(panel), "bin", "reach-capture")
		for _, name := range []string{filepath.Dir(panel), filepath.Dir(bin), bin} {
			fi, e := os.Lstat(name)
			if e != nil || fi.Mode()&os.ModeSymlink != 0 || fi.Mode().Perm()&0022 != 0 {
				return errSensor
			}
			// an archive unpacked by hand keeps the number of whoever packed it
			if fi.Sys().(*syscall.Stat_t).Uid != 0 && os.Lchown(name, 0, 0) != nil {
				return errSensor
			}
			if name == bin && (!fi.Mode().IsRegular() || fi.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0) {
				return errSensor
			}
		}
		uid, gid := uint64(sensorUID), uint64(sensorUID)
		if acct, e := user.Lookup("shabah-sensor"); e == nil {
			var e1, e2 error
			uid, e1 = strconv.ParseUint(acct.Uid, 10, 32)
			gid, e2 = strconv.ParseUint(acct.Gid, 10, 32)
			if e1 != nil || e2 != nil || uid == 0 || gid == 0 {
				return errSensor
			}
		} else if _, e := user.LookupId(strconv.Itoa(sensorUID)); e == nil {
			return errSensor // somebody else's
		}
		child, stop := context.WithCancel(ctx)
		defer stop()
		cmd := exec.CommandContext(child, bin, "-capture", "-pipe", "-protocol", "tcp", "-interface", device, "-listener", list)
		cmd.Env = []string{"GOMAXPROCS=1", "GOMEMLIMIT=48MiB"}
		cmd.Dir = "/"
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}, AmbientCaps: []uintptr{unix.CAP_NET_RAW}, Pdeathsig: syscall.SIGKILL}
		rd, e := cmd.StdoutPipe()
		if e != nil {
			return errSensor
		}
		if cmd.Start() != nil {
			rd.Close()
			return errSensor
		}
		err := consumeSensor(rd, locals, emit)
		stop()
		_ = cmd.Wait()
		return err
	}
}

// Only the fixed, scoped wire type is accepted. Even a damaged helper
// cannot supply rejection events or unbounded strings through this pipe.
func consumeSensor(rd io.Reader, locals map[string]bool, emit func(wire.Message)) error {
	s := bufio.NewScanner(rd)
	s.Buffer(make([]byte, 4096), 4096)
	for s.Scan() {
		var m wire.Message
		if json.Unmarshal(s.Bytes(), &m) != nil || m.Boot <= 0 || (m.Health == nil) == (m.Flow == nil) {
			return errSensor
		}
		if f := m.Flow; f != nil {
			peer, e := netip.ParseAddrPort(f.Peer)
			if e != nil || peer.Addr().Zone() != "" || !peer.Addr().IsGlobalUnicast() || !locals[f.Listener] || !valid(*f) || f.Packets[0] < 0 || f.Packets[1] < 0 || f.Bytes[0] < 0 || f.Bytes[1] < 0 {
				return errSensor
			}
		}
		emit(m)
	}
	if s.Err() != nil {
		return errSensor
	}
	return io.EOF
}
