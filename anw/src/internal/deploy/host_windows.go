package deploy

import (
	"errors"
	"syscall"
	"unsafe"
)

var (
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	getSystemTimes = kernel32.NewProc("GetSystemTimes")
	globalMemory   = kernel32.NewProc("GlobalMemoryStatusEx")
	getDiskFree    = kernel32.NewProc("GetDiskFreeSpaceExW")
)

// cpuTimes returns cumulative idle and total CPU time in arbitrary units.
func cpuTimes() (idle, total uint64, err error) {
	var i, k, u syscall.Filetime
	r, _, e := getSystemTimes.Call(uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
	if r == 0 {
		return 0, 0, e
	}
	v := func(f syscall.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }
	return v(i), v(k) + v(u), nil // kernel time already includes idle
}

func memUsed() (float64, error) {
	var m struct {
		length, load                                     uint32
		totalPhys, availPhys, totalPage, availPage       uint64
		totalVirtual, availVirtual, availExtendedVirtual uint64
	}
	m.length = uint32(unsafe.Sizeof(m))
	if r, _, e := globalMemory.Call(uintptr(unsafe.Pointer(&m))); r == 0 {
		return 0, e
	}
	if m.totalPhys == 0 {
		return 0, errors.New("no physical memory reported")
	}
	return 100 * (1 - float64(m.availPhys)/float64(m.totalPhys)), nil
}

func diskUsed(path string) (float64, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var avail, total, free uint64
	if r, _, e := getDiskFree.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&avail)), uintptr(unsafe.Pointer(&total)), uintptr(unsafe.Pointer(&free))); r == 0 {
		return 0, e
	}
	if total == 0 {
		return 0, errors.New("disk reports no capacity")
	}
	return 100 * (1 - float64(avail)/float64(total)), nil
}
