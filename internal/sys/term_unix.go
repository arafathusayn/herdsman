//go:build darwin || linux

package sys

import (
	"time"

	"golang.org/x/sys/unix"
)

// setTermios is a variable so that a test can make the call fail.
var setTermios = unix.IoctlSetTermios

// RawMode is a terminal switched to raw mode, holding what Restore puts back.
type RawMode struct {
	fd    int
	saved unix.Termios
}

// SaveMode saves the terminal mode on fd without changing it, so that
// Restore can put it back later.
func SaveMode(fd int) (*RawMode, error) {
	saved, err := unix.IoctlGetTermios(fd, reqGetTermios)
	if err != nil {
		return nil, err
	}
	return &RawMode{fd: fd, saved: *saved}, nil
}

// MakeRaw switches the terminal on fd to raw mode: input arrives byte by byte,
// unechoed and without signal keys, and output is not post-processed.
func MakeRaw(fd int) (*RawMode, error) {
	mode, err := SaveMode(fd)
	if err != nil {
		return nil, err
	}
	raw := mode.saved
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	raw.Oflag &^= unix.OPOST
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cflag &^= unix.CSIZE | unix.PARENB
	raw.Cflag |= unix.CS8
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	if err := setTermios(fd, reqSetTermios, &raw); err != nil {
		return nil, err
	}
	return mode, nil
}

// HideInput stops the terminal on fd from showing what is typed, until restore.
// Lines and signal keys work as before.
func HideInput(fd int) (restore func() error, err error) {
	mode, err := SaveMode(fd)
	if err != nil {
		return nil, err
	}
	hidden := mode.saved
	hidden.Lflag &^= unix.ECHO
	hidden.Lflag |= unix.ICANON | unix.ISIG
	hidden.Iflag |= unix.ICRNL
	if err := setTermios(fd, reqSetTermios, &hidden); err != nil {
		return nil, err
	}
	return mode.Restore, nil
}

// Restore puts the terminal back to the mode the RawMode saved.
func (m *RawMode) Restore() error {
	return unix.IoctlSetTermios(m.fd, reqSetTermios, &m.saved)
}

// IsTerminal reports whether fd is a terminal.
func IsTerminal(fd int) bool {
	_, err := unix.IoctlGetTermios(fd, reqGetTermios)
	return err == nil
}

// TerminalSize returns the size of the terminal on fd, in cells.
func TerminalSize(fd int) (cols, rows int, err error) {
	ws, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
	if err != nil {
		return 0, 0, err
	}
	return int(ws.Col), int(ws.Row), nil
}

// SetLinkTime sets the modification time of the symbolic link at path, and not
// of what it points to. The access time is set to the same value.
func SetLinkTime(path string, mtime time.Time) error {
	stamp := unix.NsecToTimespec(mtime.UnixNano())
	return unix.UtimesNanoAt(unix.AT_FDCWD, path, []unix.Timespec{stamp, stamp}, unix.AT_SYMLINK_NOFOLLOW)
}
