package game

import (
	"fmt"
	"sort"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/inpututil"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/link"
)

// buttonPins are the switch pins, for labels.
var buttonPins = arduino.ButtonPins

// testScreen is the F1 hardware test page: drive each light, watch every
// switch input live, and see the firmware's switch health counters. It is
// the in-app equivalent of fosmctl, for use while the app holds the port.
type testScreen struct {
	status  arduino.Status
	diag    arduino.Diag
	pins    map[int]bool // D40-D49: true = LOW (closed)
	changes map[int]int  // changes seen per pin since opening
	lastIn  map[int]time.Time
	log     []string // recent replies, newest last
}

func (g *Game) openTest() {
	g.test = &testScreen{
		status:  g.sess.Status,
		pins:    map[int]bool{},
		changes: map[int]int{},
		lastIn:  map[int]time.Time{},
	}
	g.log.Event("test_screen", "open")
	g.send("test inputs")
}

func (g *Game) send(cmd string) {
	if g.link == nil {
		g.test.note("offline: " + cmd)
		return
	}
	g.log.Event("test_cmd", cmd)
	g.link.Send(cmd)
}

func (t *testScreen) note(s string) {
	t.log = append(t.log, time.Now().Format("15:04:05")+"  "+s)
	if len(t.log) > 6 {
		t.log = t.log[len(t.log)-6:]
	}
}

func (t *testScreen) ack(m link.Msg) {
	if m.Ack.OK {
		t.note(m.Cmd + ": ok")
	} else {
		t.note(fmt.Sprintf("%s: %s", m.Cmd, m.Ack.Err))
	}
}

func (t *testScreen) input(in arduino.Input) {
	if prev, seen := t.pins[in.Pin]; seen && prev != in.Active {
		t.changes[in.Pin]++
	}
	t.pins[in.Pin] = in.Active
	t.lastIn[in.Pin] = time.Now()
}

func (t *testScreen) update(g *Game) error {
	// ESC here is the only way to quit the game from the keyboard.
	if inpututil.IsKeyJustPressed(ebiten.KeyEscape) {
		return g.quit("esc on the test screen")
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyF1) {
		g.send("test off")
		g.log.Event("test_screen", "close")
		g.test = nil
		return nil
	}
	keys := []ebiten.Key{ebiten.Key1, ebiten.Key2, ebiten.Key3, ebiten.Key4, ebiten.Key5, ebiten.Key6}
	for i, k := range keys {
		if inpututil.IsKeyJustPressed(k) {
			on := 1
			if i < len(t.status.Buttons) && t.status.Buttons[i].LED {
				on = 0
			}
			g.send(fmt.Sprintf("test led %d %d", i+1, on))
		}
	}
	switch {
	case inpututil.IsKeyJustPressed(ebiten.KeyA):
		g.send("test leds 1")
	case inpututil.IsKeyJustPressed(ebiten.KeyO):
		g.send("test leds 0")
	case inpututil.IsKeyJustPressed(ebiten.KeyC):
		g.send("test chase")
	case inpututil.IsKeyJustPressed(ebiten.KeyF2):
		g.toggleMock()
	case inpututil.IsKeyJustPressed(ebiten.KeyR):
		clear(t.changes)
		g.send("test inputs")
	}
	return nil
}

func (t *testScreen) draw(g *Game, dst *ebiten.Image, now time.Time) {
	vector.FillRect(dst, 0, 0, ScreenW, ScreenH-40, withAlpha(colShadow, 0.82), false)
	title := "BUTTON BOX TEST"
	if g.mock != nil {
		title = "BUTTON BOX TEST: MOCK MODE"
	}
	g.say(dst, title, true, 44, ScreenW/2, 50, colGold)
	g.say(dst, "1-6 toggle a light   ·   A all on   ·   O all off   ·   C chase   ·   R reset counts   ·   F2 mock mode",
		false, 22, ScreenW/2, 95, colDim)

	g.drawButtons(dst, t.status.Buttons, 205, 46, 138)
	spacing := float64(46 * 3)
	x0 := float64(ScreenW)/2 - spacing*float64(arduino.ButtonCount-1)/2
	for i := range arduino.ButtonCount {
		x := x0 + spacing*float64(i)
		pressed := i < len(t.status.Buttons) && t.status.Buttons[i].Pressed
		state, col := "released", colDim
		if pressed {
			state, col = "PRESSED", colGreen
		}
		g.say(dst, fmt.Sprintf("Button %d", i+1), true, 22, x, 280, colText)
		g.say(dst, fmt.Sprintf("D%d  %s", buttonPins[i], state), false, 19, x, 306, col)
		if len(t.diag.Edges) > i {
			g.say(dst, fmt.Sprintf("edges %d · presses %d", t.diag.Edges[i], t.diag.Presses[i]), false, 16, x, 330, colDim)
		}
	}

	// Raw input pins, D40-D49.
	g.drawText(dst, "Raw inputs (changes since opened):", true, 20, 120, 380, colText, text.AlignStart)
	pins := make([]int, 0, 10)
	for p := 40; p <= 49; p++ {
		pins = append(pins, p)
	}
	sort.Ints(pins)
	for k, p := range pins {
		x := 120 + float64(k%5)*210
		y := 418 + float64(k/5)*34
		active, seen := t.pins[p]
		label, col := "?", colDim
		if seen {
			label, col = "HIGH", colDim
			if active {
				label, col = "LOW", colGreen
			}
		}
		if at, ok := t.lastIn[p]; ok && now.Sub(at) < 300*time.Millisecond {
			col = colGold
		}
		name := fmt.Sprintf("D%d", p)
		for i, bp := range buttonPins {
			if bp == p {
				name = fmt.Sprintf("D%d (btn %d)", p, i+1)
			}
		}
		g.drawText(dst, fmt.Sprintf("%s %s ×%d", name, label, t.changes[p]), false, 18, x, y, col, text.AlignStart)
	}

	// Foot switch: lights up gold while pressed.
	fs, fcol := "Foot switch: not found (SPACE starts games)", colDim
	if st := g.pedal.State(); st.Connected {
		fs, fcol = "Foot switch: connected ("+st.Device+")  ·  press it to test", colText
		if now.Sub(g.pedalAt) < 400*time.Millisecond {
			fs, fcol = "Foot switch: PRESSED", colGold
		}
	} else if st.Err != nil {
		fs, fcol = "Foot switch: can't read it: "+shorten(st.Err.Error(), 70), colRed
	} else if g.settings.FootSwitch == "off" {
		fs = "Foot switch: off (foot_switch setting)"
	}
	g.drawText(dst, fs, false, 18, 120, 482, fcol, text.AlignStart)

	st := t.status
	g.drawText(dst, fmt.Sprintf("state %s · uptime %.0f s · max loop %d µs · rx errors %d · tx dropped %d",
		st.State, float64(st.UptimeMs)/1000, st.MaxLoopUs, st.RxErrors, st.TxDropped),
		false, 18, 120, 510, colDim, text.AlignStart)
	for i, l := range t.log {
		g.drawText(dst, l, false, 17, 120, 545+float64(i)*22, colText, text.AlignStart)
	}
}
