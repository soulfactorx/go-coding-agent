//go:build !linux && !darwin && !freebsd

package term

import (
	"errors"
	"os"
	"runtime"
)

// IsTerminal reports whether f is a character device.
func IsTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// MakeRaw is not implemented on this platform.
func MakeRaw(*os.File) (func(), error) {
	return nil, errors.New("interactive mode is not supported on " + runtime.GOOS + "; use -p, or run under WSL")
}

// Size returns a default size.
func Size(*os.File) (w, h int) { return 80, 24 }

// NotifyResize does nothing on this platform.
func NotifyResize(chan os.Signal) {}
