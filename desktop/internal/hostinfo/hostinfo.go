// Package hostinfo answers questions about the laptop: is the game app
// running, is it on mains power, is there disk space for the logs.
package hostinfo

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// AppName is the game app's process name (as in /proc/<pid>/comm).
const AppName = "fosmfrenzy"

// NotifierName is the notifier's process name.
const NotifierName = "fosmnotify"

// FindApp returns the pids of running game apps.
func FindApp() []int { return FindProcess(AppName) }

// FindProcess returns the pids of processes whose /proc comm is name.
func FindProcess(name string) []int {
	dirs, _ := filepath.Glob("/proc/[0-9]*/comm")
	var pids []int
	for _, d := range dirs {
		b, err := os.ReadFile(d)
		if err != nil || strings.TrimSpace(string(b)) != name {
			continue
		}
		if pid, err := strconv.Atoi(filepath.Base(filepath.Dir(d))); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

// Args returns a process's command-line arguments (nil if it has gone).
func Args(pid int) []string {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
}

// Power is the laptop's supply state.
type Power int

const (
	NoBattery Power = iota // a desktop, or no supply info
	OnMains
	OnBattery
)

// PowerState reads /sys/class/power_supply.
func PowerState() Power {
	supplies, _ := filepath.Glob("/sys/class/power_supply/*")
	sawMains := false
	for _, s := range supplies {
		typ, _ := os.ReadFile(filepath.Join(s, "type"))
		if strings.TrimSpace(string(typ)) != "Mains" {
			continue
		}
		sawMains = true
		online, _ := os.ReadFile(filepath.Join(s, "online"))
		if strings.TrimSpace(string(online)) == "1" {
			return OnMains
		}
	}
	if sawMains {
		return OnBattery
	}
	return NoBattery
}

// FreeBytes is the space available to this user on the filesystem holding
// path (-1 if unknown).
func FreeBytes(path string) int64 {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return -1
	}
	return int64(st.Bavail) * int64(st.Bsize)
}
