// Package pty opens a pseudo-terminal, for commands that want a person at one.
package pty

import (
	"bytes"
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// Open returns a new pseudo-terminal's controlling and terminal sides.
func Open() (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var name [128]byte
	if err := errors.Join(ioctl(master, syscall.TIOCPTYGRANT, nil), ioctl(master, syscall.TIOCPTYUNLK, nil), ioctl(master, syscall.TIOCPTYGNAME, unsafe.Pointer(&name))); err != nil {
		master.Close()
		return nil, nil, err
	}
	path := string(name[:bytes.IndexByte(name[:], 0)])
	slave, err = os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}

func ioctl(f *os.File, req uintptr, arg unsafe.Pointer) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), req, uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}
