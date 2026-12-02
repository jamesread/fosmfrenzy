package hostinfo

import (
	"strings"
	"testing"
)

const xsetBlanking = `Screen Saver:
  prefer blanking:  yes    allow exposures:  yes
  timeout:  600    cycle:  600
DPMS (Display Power Management Signaling):
  Standby: 600    Suspend: 900    Off: 1200
  DPMS is Enabled
  Monitor is On
`

const xsetOff = `Screen Saver:
  prefer blanking:  yes    allow exposures:  yes
  timeout:  0    cycle:  600
DPMS (Display Power Management Signaling):
  Standby: 600    Suspend: 600    Off: 600
  DPMS is Disabled
`

func TestParseXset(t *testing.T) {
	got := parseXset(xsetBlanking)
	if len(got) != 2 || got[0].Name != "X screen saver" || !strings.Contains(got[0].Detail, "10m0s") ||
		got[1].Fix != "xset -dpms" || !strings.Contains(got[1].Detail, "10m0s") {
		t.Fatalf("blanking: %+v", got)
	}
	if got := parseXset(xsetOff); len(got) != 0 {
		t.Errorf("all off: %+v", got)
	}
	asleep := strings.Replace(xsetBlanking, "Monitor is On", "Monitor is Off", 1)
	if got := parseXset(asleep); len(got) != 3 || !strings.Contains(got[2].Detail, "off now") {
		t.Errorf("monitor off: %+v", got)
	}
}

func TestScreenSleepOK(t *testing.T) {
	if (ScreenSleep{}).OK() != true {
		t.Error("empty should be OK")
	}
	if (ScreenSleep{Unchecked: []string{"x"}}).OK() {
		t.Error("unchecked is not OK")
	}
}
