package hostinfo

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ScreenIssue is one thing that can blank, lock or sleep the screen while
// nobody touches the keyboard or mouse. At the event that is most of the
// time: the arcade buttons talk to the Arduino, not to X.
type ScreenIssue struct {
	Name   string `json:"name"`   // short label, e.g. "X screen saver"
	Detail string `json:"detail"` // what it will do
	Fix    string `json:"fix"`    // a command or step that stops it
}

// ScreenSleep is what ScreenSleepState found.
type ScreenSleep struct {
	Issues []ScreenIssue `json:"issues"`
	// Unchecked lists checks that could not run (no DISPLAY, no xset…),
	// so an empty Issues list is not mistaken for all clear.
	Unchecked []string `json:"unchecked,omitempty"`
}

// OK reports whether everything was checked and nothing will blank, lock
// or sleep the screen.
func (s ScreenSleep) OK() bool { return len(s.Issues) == 0 && len(s.Unchecked) == 0 }

// lockers are idle-lock and screen-saver daemons (process names).
var lockers = map[string]string{
	"xautolock":         "locks the screen after the idle time it was started with",
	"xss-lock":          "locks the screen when X's screen saver starts",
	"xscreensaver":      "runs a screen saver (and may lock)",
	"light-locker":      "locks the screen when X's screen saver starts",
	"xidlehook":         "runs an idle action (usually a lock)",
	"xsecurelock":       "screen locker",
	"gnome-screensaver": "screen saver and lock",
	"swayidle":          "runs an idle action (usually a lock)",
	"hypridle":          "runs an idle action (usually a lock)",
}

// lockedNow are lockers whose process means the screen is locked now.
var lockedNow = []string{"i3lock", "slock", "xlock", "swaylock", "hyprlock", "betterlockscreen"}

// ScreenSleepState checks the X server's screen saver and DPMS, running
// screen lockers, systemd-logind's idle and lid actions and, on GNOME, its
// idle and lock settings. It runs a few short commands (2 s timeout each).
func ScreenSleepState() ScreenSleep {
	var s ScreenSleep
	if out, err := run("xset", "q"); err != nil {
		s.Unchecked = append(s.Unchecked, "X screen saver and DPMS ("+shortErr(err)+")")
	} else {
		s.Issues = append(s.Issues, parseXset(out)...)
	}
	for name, what := range lockers {
		if len(FindProcess(name)) > 0 {
			s.Issues = append(s.Issues, ScreenIssue{"Screen locker", name + " is running: " + what,
				"pkill " + name + " (and remove it from the window manager's autostart for the event)"})
		}
	}
	for _, name := range lockedNow {
		if len(FindProcess(name)) > 0 {
			s.Issues = append(s.Issues, ScreenIssue{"Screen locked", name + " is running: the screen is LOCKED now",
				"unlock it, then stop whatever starts " + name})
		}
	}
	s.Issues = append(s.Issues, logindIssues(&s)...)
	if strings.Contains(strings.ToUpper(os.Getenv("XDG_CURRENT_DESKTOP")), "GNOME") {
		s.Issues = append(s.Issues, gnomeIssues()...)
	}
	return s
}

func run(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if name == "xset" && os.Getenv("DISPLAY") == "" {
		cmd.Env = append(os.Environ(), "DISPLAY=:0") // e.g. fosmctl over ssh
	}
	out, err := cmd.Output()
	return string(out), err
}

func shortErr(err error) string {
	s := err.Error()
	if len(s) > 60 {
		s = s[:60] + "…"
	}
	return s
}

var (
	reSaver   = regexp.MustCompile(`timeout:\s+(\d+)`)
	reDPMS    = regexp.MustCompile(`Standby:\s+(\d+)\s+Suspend:\s+(\d+)\s+Off:\s+(\d+)`)
	reMonitor = regexp.MustCompile(`Monitor is (\w+)`)
)

// parseXset reads `xset q`.
func parseXset(out string) []ScreenIssue {
	var issues []ScreenIssue
	if m := reSaver.FindStringSubmatch(out); m != nil && m[1] != "0" {
		n, _ := strconv.Atoi(m[1])
		issues = append(issues, ScreenIssue{"X screen saver", "blanks the screen after " + secs(n) + " idle", "xset s off"})
	}
	if strings.Contains(out, "DPMS is Enabled") {
		if m := reDPMS.FindStringSubmatch(out); m != nil {
			first := 0
			for _, v := range m[1:] {
				if n, _ := strconv.Atoi(v); n > 0 && (first == 0 || n < first) {
					first = n
				}
			}
			if first > 0 {
				issues = append(issues, ScreenIssue{"DPMS (energy saving)", "turns the monitor off after " + secs(first) + " idle", "xset -dpms"})
			}
		}
		if m := reMonitor.FindStringSubmatch(out); m != nil && m[1] != "On" {
			issues = append(issues, ScreenIssue{"Monitor", "is in " + strings.ToLower(m[1]) + " now", "move the mouse, then xset -dpms"})
		}
	}
	return issues
}

func secs(n int) string { return (time.Duration(n) * time.Second).String() }

func logindProp(name string) (string, error) {
	out, err := run("busctl", "get-property", "org.freedesktop.login1", "/org/freedesktop/login1",
		"org.freedesktop.login1.Manager", name)
	if err != nil {
		return "", err
	}
	// `s "suspend"` or `t 1800000000`
	f := strings.SplitN(strings.TrimSpace(out), " ", 2)
	if len(f) < 2 {
		return "", fmt.Errorf("unexpected %q", out)
	}
	return strings.Trim(f[1], `"`), nil
}

func logindIssues(s *ScreenSleep) []ScreenIssue {
	var issues []ScreenIssue
	idle, err := logindProp("IdleAction")
	if err != nil {
		s.Unchecked = append(s.Unchecked, "systemd-logind ("+shortErr(err)+")")
		return nil
	}
	if idle != "ignore" && idle != "" {
		after := ""
		if us, err := logindProp("IdleActionUSec"); err == nil {
			if n, err := strconv.ParseInt(us, 10, 64); err == nil {
				after = " after " + (time.Duration(n) * time.Microsecond).String() + " idle"
			}
		}
		issues = append(issues, ScreenIssue{"Idle action (logind)", "the laptop will " + idle + after,
			"set IdleAction=ignore in /etc/systemd/logind.conf, then systemctl restart systemd-logind"})
	}
	// With an external monitor connected logind uses the "docked" action.
	docked, err := logindProp("HandleLidSwitchDocked")
	if err == nil && docked != "ignore" && docked != "" {
		issues = append(issues, ScreenIssue{"Lid switch (logind)", "closing the lid will " + docked + " even with the external monitor in",
			"set HandleLidSwitchDocked=ignore in /etc/systemd/logind.conf"})
	}
	return issues
}

func gnomeIssues() []ScreenIssue {
	var issues []ScreenIssue
	if out, err := run("gsettings", "get", "org.gnome.desktop.session", "idle-delay"); err == nil {
		f := strings.Fields(out)
		if n, err := strconv.Atoi(f[len(f)-1]); err == nil && n > 0 {
			issues = append(issues, ScreenIssue{"GNOME idle", "blanks the screen after " + secs(n) + " idle",
				"gsettings set org.gnome.desktop.session idle-delay 0"})
		}
	}
	if out, err := run("gsettings", "get", "org.gnome.desktop.screensaver", "lock-enabled"); err == nil && strings.TrimSpace(out) == "true" {
		issues = append(issues, ScreenIssue{"GNOME lock", "locks the screen when it blanks",
			"gsettings set org.gnome.desktop.screensaver lock-enabled false"})
	}
	if out, err := run("gsettings", "get", "org.gnome.settings-daemon.plugins.power", "sleep-inactive-ac-type"); err == nil &&
		!strings.Contains(out, "nothing") {
		issues = append(issues, ScreenIssue{"GNOME power", "sleeps on mains power when idle (" + strings.Trim(strings.TrimSpace(out), "'") + ")",
			"gsettings set org.gnome.settings-daemon.plugins.power sleep-inactive-ac-type nothing"})
	}
	return issues
}
