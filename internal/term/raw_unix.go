//go:build linux || darwin || freebsd

package term

import (
	"os"
	"os/signal"
	"syscall"
	"unsafe"
)

func ioctl(fd uintptr, req uintptr, p unsafe.Pointer) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(p)); e != 0 {
		return e
	}
	return nil
}

// IsTerminal reports whether f is a terminal.
func IsTerminal(f *os.File) bool {
	var t syscall.Termios
	return ioctl(f.Fd(), ioctlGet, unsafe.Pointer(&t)) == nil
}

// MakeRaw puts f into raw mode and returns a function that restores it.
func MakeRaw(f *os.File) (func(), error) {
	var old syscall.Termios
	if err := ioctl(f.Fd(), ioctlGet, unsafe.Pointer(&old)); err != nil {
		return nil, err
	}
	t := old
	t.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	t.Oflag &^= syscall.OPOST
	t.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Cflag &^= syscall.CSIZE | syscall.PARENB
	t.Cflag |= syscall.CS8
	t.Cc[syscall.VMIN], t.Cc[syscall.VTIME] = 1, 0
	if err := ioctl(f.Fd(), ioctlSet, unsafe.Pointer(&t)); err != nil {
		return nil, err
	}
	return func() { _ = ioctl(f.Fd(), ioctlSet, unsafe.Pointer(&old)) }, nil
}

// Size returns the terminal size in columns and rows.
func Size(f *os.File) (w, h int) {
	var ws struct{ row, col, x, y uint16 }
	if ioctl(f.Fd(), syscall.TIOCGWINSZ, unsafe.Pointer(&ws)) != nil || ws.col == 0 || ws.row == 0 {
		return 80, 24
	}
	return int(ws.col), int(ws.row)
}

// NotifyResize sends on c whenever the terminal size changes.
func NotifyResize(c chan os.Signal) { signal.Notify(c, syscall.SIGWINCH) }
