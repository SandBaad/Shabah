package sys

import (
	"os"
	"strconv"
	"strings"
	_ "unsafe"
)

//go:linkname HostProc github.com/shirou/gopsutil/v4/internal/common.HostProc
func HostProc(combineWith ...string) string

// MemoryOf is the memory a process really has in use, 0 if it is not known.
func MemoryOf(pid int) uint64 {
	b, err := os.ReadFile(HostProc(strconv.Itoa(pid), "statm"))
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return 0
	}
	pages, _ := strconv.ParseUint(f[1], 10, 64)
	return pages * uint64(os.Getpagesize())
}
