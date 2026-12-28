//go:build limits && darwin

package limits_test

import (
	"bytes"
	"os"
	"syscall"
	"testing"
	"unsafe"
)

func openPTY(t testing.TB) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = master.Close()
		}
	}()
	var name [128]byte
	ioctl(t, master, syscall.TIOCPTYGRANT, nil)
	ioctl(t, master, syscall.TIOCPTYUNLK, nil)
	ioctl(t, master, syscall.TIOCPTYGNAME, unsafe.Pointer(&name))
	idx := bytes.IndexByte(name[:], 0)
	if idx <= 0 {
		t.Fatal("unterminated pty slave name")
	}
	path := string(name[:idx])
	slave, err = os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	ok = true
	return master, slave
}

func ioctl(t testing.TB, f *os.File, req uintptr, arg unsafe.Pointer) {
	t.Helper()
	raw, err := f.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var errno syscall.Errno
	if err := raw.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	}); err != nil {
		t.Fatal(err)
	}
	if errno != 0 {
		t.Fatal(errno)
	}
}
