package game

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
)

// The game runs on the external monitor while the laptop screen shows
// "fosmctl check". Display placement is re-checked every few seconds, so
// a monitor plugged in (or replugged) after start-up is picked up.
const displayEvery = 3 * time.Second

// ChooseMonitor picks a monitor for the "display" setting. With "auto"
// that is the last monitor when there are several (the first is the
// primary, normally the laptop panel), else the only one. ok is false
// when a specific monitor was asked for and isn't there.
func ChooseMonitor(want string) (m *ebiten.MonitorType, external bool, ok bool) {
	ms := ebiten.AppendMonitors(nil)
	if len(ms) == 0 {
		return nil, false, false
	}
	pick := func(i int) (*ebiten.MonitorType, bool, bool) { return ms[i], i > 0, true }
	switch {
	case want == "" || want == "auto":
		return pick(len(ms) - 1)
	default:
		if i, err := strconv.Atoi(want); err == nil {
			if i >= 0 && i < len(ms) {
				return pick(i)
			}
			return ms[0], false, false
		}
		for i, mon := range ms {
			if strings.Contains(strings.ToLower(mon.Name()), strings.ToLower(want)) {
				return pick(i)
			}
		}
		return ms[0], false, false
	}
}

// DescribeMonitors lists monitors for -list-displays and the log.
func DescribeMonitors() []string {
	var out []string
	for i, m := range ebiten.AppendMonitors(nil) {
		w, h := m.Size()
		role := "primary"
		if i > 0 {
			role = "external"
		}
		out = append(out, fmt.Sprintf("%d: %s %dx%d (%s)", i, m.Name(), w, h, role))
	}
	return out
}

// placeWindow puts the window on the chosen monitor and applies the
// fullscreen setting. It only acts when something changed.
func (g *Game) placeWindow(now time.Time) {
	if now.Before(g.displayAt) {
		return
	}
	g.displayAt = now.Add(displayEvery)
	m, external, ok := ChooseMonitor(g.settings.Display)
	if m == nil {
		return
	}
	full := g.settings.Fullscreen == "on" || (g.settings.Fullscreen == "auto" && external)
	if m == g.monitor && full == g.fullscreen {
		return
	}
	g.monitor, g.fullscreen = m, full
	w, h := m.Size()
	g.log.Event("display", map[string]any{"monitor": m.Name(), "size": fmt.Sprintf("%dx%d", w, h),
		"external": external, "fullscreen": full, "found": ok, "all": DescribeMonitors()})
	ebiten.SetMonitor(m)
	ebiten.SetFullscreen(full)
}
