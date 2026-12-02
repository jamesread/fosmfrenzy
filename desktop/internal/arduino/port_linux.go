package arduino

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"golang.org/x/sys/unix"
)

// Baud is the controller's serial rate (exact on a 16 MHz Mega 2560).
const Baud = 1000000

// FindPort returns the controller's serial device: the first Arduino under
// /dev/serial/by-id (stable across replugs), else the first /dev/ttyACM*.
func FindPort() (string, error) {
	for _, pattern := range []string{"/dev/serial/by-id/*Arduino*", "/dev/ttyACM*"} {
		matches, _ := filepath.Glob(pattern)
		sort.Strings(matches)
		if len(matches) > 0 {
			return matches[0], nil
		}
	}
	return "", errors.New("no Arduino serial port found (is the USB cable plugged in?)")
}

// Open opens the controller's serial port in raw mode at Baud.
//
// HUPCL is cleared so DTR stays asserted when the port is closed. Opening
// a port normally raises DTR, and a DTR edge resets an Arduino; with DTR
// left up, only the very first open after the board powers up resets it,
// and later reconnects (or app restarts) find the game still running.
//
// The port is opened exclusively (TIOCEXCL) so a second app instance or
// tool cannot interleave commands with this one. The returned file is
// non-blocking, so Close unblocks a pending Read and write deadlines work.
func Open(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	fail := func(what string, err error) (*os.File, error) {
		unix.Close(fd)
		return nil, fmt.Errorf("%s %s: %w", what, path, err)
	}
	if err := unix.IoctlSetInt(fd, unix.TIOCEXCL, 0); err != nil {
		return fail("lock", err)
	}
	t, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return fail("get termios", err)
	}
	want := *t
	want.Iflag = 0
	want.Oflag = 0
	want.Lflag = 0
	want.Cflag = unix.CS8 | unix.CREAD | unix.CLOCAL | unix.B1000000
	want.Cc[unix.VMIN] = 1
	want.Cc[unix.VTIME] = 0
	// Only touch the settings when they differ: every set makes the USB
	// serial chip reconfigure, and the Mega's 16U2 then sends a burst of
	// stale bytes (fragments of the board's own output) back into the
	// 2560. Those arrive as junk commands (see AGENTS.md).
	if *t != want {
		if err := unix.IoctlSetTermios(fd, unix.TCSETS, &want); err != nil {
			return fail("set termios", err)
		}
	}
	// Drop anything buffered before we got here (boot noise, old lines).
	_ = unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH)
	return os.NewFile(uintptr(fd), path), nil
}
