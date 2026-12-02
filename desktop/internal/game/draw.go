package game

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"

	"fosmfrenzy/internal/arduino"
	"fosmfrenzy/internal/session"
)

var (
	colText     = color.RGBA{0xff, 0xff, 0xff, 0xff}
	colDim      = color.RGBA{0xc8, 0xd8, 0xf2, 0xff}
	colGold     = color.RGBA{0xff, 0xd5, 0x4a, 0xff}
	colGreen    = color.RGBA{0x49, 0xd1, 0x7a, 0xff}
	colRed      = color.RGBA{0xff, 0x5a, 0x5a, 0xff}
	colTitleRed = color.RGBA{0xe5, 0x39, 0x35, 0xff}
	colShadow   = color.RGBA{0x05, 0x0b, 0x1f, 0xff}
	colBtn      = color.RGBA{0x2e, 0x9e, 0x4f, 0xff}
	colBtnHover = color.RGBA{0x3f, 0xbf, 0x63, 0xff}
	colBauble   = color.RGBA{0x8e, 0x1f, 0x2b, 0xff}
	colCap      = color.RGBA{0xb8, 0xbc, 0xc8, 0xff}
)

// Real button colours by position (1-6: red, green, red, green, red,
// green): lit and unlit shades.
var (
	litRed, litGreen   = color.RGBA{0xff, 0x4d, 0x4d, 0xff}, color.RGBA{0x4d, 0xf0, 0x7a, 0xff}
	darkRed, darkGreen = colBauble, color.RGBA{0x1b, 0x5e, 0x30, 0xff}
	buttonLit          = []color.RGBA{litRed, litGreen, litRed, litGreen, litRed, litGreen}
	buttonDark         = []color.RGBA{darkRed, darkGreen, darkRed, darkGreen, darkRed, darkGreen}
)

type fonts struct {
	bold, regular *text.GoTextFaceSource
	faces         map[string]*text.GoTextFace
}

func loadFonts() (*fonts, error) {
	b, err := text.NewGoTextFaceSource(bytes.NewReader(gobold.TTF))
	if err != nil {
		return nil, err
	}
	r, err := text.NewGoTextFaceSource(bytes.NewReader(goregular.TTF))
	if err != nil {
		return nil, err
	}
	return &fonts{bold: b, regular: r, faces: map[string]*text.GoTextFace{}}, nil
}

func (f *fonts) face(bold bool, size float64) *text.GoTextFace {
	key := fmt.Sprintf("%v/%v", bold, size)
	if fc, ok := f.faces[key]; ok {
		return fc
	}
	src := f.regular
	if bold {
		src = f.bold
	}
	fc := &text.GoTextFace{Source: src, Size: size}
	f.faces[key] = fc
	return fc
}

// drawText draws s with a drop shadow so it stays readable over the scene.
func (g *Game) drawText(dst *ebiten.Image, s string, bold bool, size, x, y float64, c color.Color, align text.Align) {
	face := g.fonts.face(bold, size)
	off := math.Max(2, size/22)

	op := &text.DrawOptions{}
	op.PrimaryAlign = align
	op.SecondaryAlign = text.AlignCenter
	op.GeoM.Translate(x+off, y+off)
	_, _, _, a := c.RGBA()
	op.ColorScale.ScaleWithColor(withAlpha(colShadow, 0.6*float64(a)/0xffff))
	text.Draw(dst, s, face, op)

	op.GeoM.Translate(-off, -off)
	op.ColorScale.Reset()
	op.ColorScale.ScaleWithColor(c)
	text.Draw(dst, s, face, op)
}

// say draws centred text at (x, y).
func (g *Game) say(dst *ebiten.Image, s string, bold bool, size, x, y float64, c color.Color) {
	g.drawText(dst, s, bold, size, x, y, c, text.AlignCenter)
}

// outlined draws big candy-style text with a white outline.
func (g *Game) outlined(dst *ebiten.Image, s string, size, x, y float64, fill color.Color) {
	g.drawOutlined(dst, s, size, x, y, fill, &ebiten.ColorScale{}, 0, 0)
}

// drawOutlined draws the outlined text centred on (x, y), shifted by
// (ox, oy), with cs applied to every pass.
func (g *Game) drawOutlined(dst *ebiten.Image, s string, size, x, y float64, fill color.Color, cs *ebiten.ColorScale, ox, oy float64) {
	face := g.fonts.face(true, size)
	op := &text.DrawOptions{}
	op.PrimaryAlign = text.AlignCenter
	op.SecondaryAlign = text.AlignCenter
	draw := func(dx, dy float64, c color.Color) {
		op.GeoM.Reset()
		op.GeoM.Translate(x+dx+ox, y+dy+oy)
		op.ColorScale.Reset()
		op.ColorScale.ScaleWithColor(c)
		op.ColorScale.ScaleWithColorScale(*cs)
		text.Draw(dst, s, face, op)
	}
	draw(6, 7, withAlpha(colShadow, 0.6))
	w := size / 18
	for a := 0.0; a < 2*math.Pi; a += math.Pi / 8 {
		draw(w*math.Cos(a), w*math.Sin(a), colText)
	}
	draw(0, 0, fill)
}

// fxKey names a pre-rendered outlined label.
type fxKey struct {
	s    string
	size float64
	fill color.RGBA
}

// outlinedFx is outlined, scaled about (x, y) and faded to alpha (0..1).
// The text is rendered once to an offscreen image (a handful of fixed
// labels, so the cache stays small) and that is scaled and faded, so the
// outline passes don't show through each other.
func (g *Game) outlinedFx(dst *ebiten.Image, s string, size, x, y float64, fill color.RGBA, scale, alpha float64) {
	if alpha <= 0 || scale <= 0 {
		return
	}
	k := fxKey{s, size, fill}
	img, ok := g.fxCache[k]
	if !ok {
		tw, th := text.Measure(s, g.fonts.face(true, size), 0)
		pad := size/18 + 8
		w, h := int(math.Ceil(tw+2*pad)), int(math.Ceil(th+2*pad))
		img = ebiten.NewImage(w, h)
		g.drawOutlined(img, s, size, float64(w)/2, float64(h)/2, fill, &ebiten.ColorScale{}, 0, 0)
		if g.fxCache == nil {
			g.fxCache = map[fxKey]*ebiten.Image{}
		}
		g.fxCache[k] = img
	}
	b := img.Bounds()
	op := &ebiten.DrawImageOptions{Filter: ebiten.FilterLinear}
	op.GeoM.Translate(-float64(b.Dx())/2, -float64(b.Dy())/2)
	op.GeoM.Scale(scale, scale)
	op.GeoM.Translate(x, y)
	op.ColorScale.ScaleAlpha(float32(min(1, alpha)))
	dst.DrawImage(img, op)
}

type rect struct{ x, y, w, h int }

func (r rect) contains(px, py int) bool {
	return px >= r.x && px < r.x+r.w && py >= r.y && py < r.y+r.h
}

func startButtonRect() rect { return rect{ScreenW/2 - 190, 505, 380, 96} }

// Draw renders the current screen.
func (g *Game) Draw(dst *ebiten.Image) {
	now := time.Now()
	g.scene.draw(dst)

	switch {
	case g.test != nil:
		g.test.draw(g, dst, now)
	case g.sess.Phase == session.Title || g.sess.Phase == session.Countdown || g.sess.Phase == session.Starting:
		g.drawTitle(dst, now)
	case g.sess.Phase == session.Playing:
		g.drawPlaying(dst, now)
	case g.sess.Phase == session.Results:
		g.drawResults(dst)
		g.drawAllDone(dst, now)
	}
	g.drawFooter(dst, now)

	if g.shotPath != "" && !g.shotDone && now.After(g.shotAt) {
		g.saveShot(dst)
	}
}

func (g *Game) saveShot(dst *ebiten.Image) {
	g.shotDone = true
	b := dst.Bounds()
	img := image.NewRGBA(b)
	dst.ReadPixels(img.Pix)
	f, err := os.Create(g.shotPath)
	if err != nil {
		log.Printf("screenshot: %v", err)
		return
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		log.Printf("screenshot: %v", err)
	}
}

func (g *Game) drawTitle(dst *ebiten.Image, now time.Time) {
	g.outlined(dst, "FOSM", 56, ScreenW/2, 95, colGold)
	g.outlined(dst, "FESTIVE FRENZY", 96, ScreenW/2, 175, colTitleRed)

	g.say(dst, "Press the button when it lights up!", true, 36, ScreenW/2, 268, colText)
	g.say(dst, fmt.Sprintf("You have %d seconds.", g.settings.GameSeconds), false, 30, ScreenW/2, 314, colDim)

	g.drawButtons(dst, g.sess.Status.Buttons, 410, 46, 138)

	r := startButtonRect()
	switch g.sess.Phase {
	case session.Countdown:
		left := g.sess.CountdownLeft(now)
		phrase, col := "Get set!", colGold
		if countdownStageAt(left) >= 2 {
			phrase, col = "On your marks…", colTitleRed
		}
		// Each phrase pops in at the start of its stage.
		into := countdownStage - (left-1)%countdownStage - 1 // time since the stage began
		g.outlinedFx(dst, phrase, 84, ScreenW/2, float64(r.y+r.h/2), col, popScale(into), 1)
	case session.Starting:
		g.outlined(dst, "GO!", 110, ScreenW/2, float64(r.y+r.h/2), colGreen)
	default:
		g.drawStartButton(dst, "START")
	}
	if g.sess.Err != "" {
		g.say(dst, g.sess.Err, true, 24, ScreenW/2, 640, colRed)
	} else if !g.online(now) {
		g.say(dst, "Waiting for the button box…", true, 24, ScreenW/2, 640, colGold)
	}
}

func (g *Game) drawStartButton(dst *ebiten.Image, label string) {
	r := startButtonRect()
	fill := colBtn
	if g.hoverBtn {
		fill = colBtnHover
	}
	drawButtonShape(dst, r, fill)
	g.say(dst, label, true, 50, float64(r.x+r.w/2), float64(r.y+r.h/2), colText)
}

func (g *Game) drawPlaying(dst *ebiten.Image, now time.Time) {
	s := g.sess
	if f := s.HitFlash(now); f > 0 {
		tint(dst, colGreen, f*0.18)
	}
	if f := s.MissFlash(now); f > 0 {
		tint(dst, colRed, f*0.18)
	}

	rem := s.Remaining(now)
	timeCol := colText
	if rem <= 5*time.Second {
		timeCol = colRed
	}
	g.say(dst, fmt.Sprintf("%.1f", rem.Seconds()), true, 110, ScreenW/2, 110, timeCol)

	// Time bar.
	frac := float32(0)
	if s.Duration > 0 {
		frac = float32(rem) / float32(s.Duration)
	}
	const barX, barY, barW, barH = 240, 185, ScreenW - 480, 18
	fillPath(dst, roundRectPath(barX, barY, barW, barH, 9), withAlpha(colShadow, 0.55))
	if frac > 0 {
		fillPath(dst, roundRectPath(barX, barY, max(barH, barW*frac), barH, 9), timeCol)
	}

	g.say(dst, "POINTS", true, 32, ScreenW/2, 250, colGold)
	scoreCol := colText
	if s.HitFlash(now) > 0 {
		scoreCol = colGreen
	}
	g.say(dst, fmt.Sprint(s.Status.Score), true, 180, ScreenW/2, 355, scoreCol)

	if f := s.HitFlash(now); f > 0 {
		y := 330 - 60*(1-f)
		fillStar(dst, ScreenW/2+250, float32(y), float32(40+10*(1-f)), withAlpha(colGold, f))
		g.say(dst, "+1", true, 40, ScreenW/2+250, y+2, withAlpha(colTitleRed, f))
	}
	if f := s.MissFlash(now); f > 0 {
		g.say(dst, "Oops!", true, 56, ScreenW/2-250, 330-60*(1-f), withAlpha(colRed, f))
	}

	// Closer together than on the title screen so the row stays clear of
	// the snowman's face, which shows how the game is going.
	g.drawButtons(dst, s.Status.Buttons, 530, 46, 120)
	g.drawEndCount(dst, now)
	g.drawGo(dst, now)

	fillPath(dst, roundRectPath(ScreenW/2-260, 619, 520, 42, 21), withAlpha(colShadow, 0.6))
	g.say(dst, fmt.Sprintf("Missed presses %d   ·   Lights missed %d", s.Status.Misses, s.Status.Expired),
		false, 24, ScreenW/2, 640, colText)
	if !g.online(now) {
		g.say(dst, "Lost contact with the button box", true, 24, ScreenW/2, 222, colRed)
	}
}

func (g *Game) drawResults(dst *ebiten.Image) {
	sum := g.sess.Summary()
	g.outlined(dst, "TIME'S UP!", 72, ScreenW/2, 95, colTitleRed)
	// Score sits on a big gold star.
	fillStar(dst, ScreenW/2+5, 315, 122, withAlpha(colShadow, 0.5))
	fillStar(dst, ScreenW/2, 308, 122, colGold)
	g.say(dst, "YOUR SCORE", true, 30, ScreenW/2, 168, colGold)
	g.say(dst, fmt.Sprint(sum.Score), true, 88, ScreenW/2, 322, colTitleRed)

	lines := []string{fmt.Sprintf("Missed presses: %d      Lights missed: %d", sum.Misses, sum.Expired)}
	var stats []string
	if sum.Accuracy >= 0 {
		stats = append(stats, fmt.Sprintf("Accuracy: %.0f%%", sum.Accuracy*100))
	}
	if sum.ReactionCount > 0 {
		stats = append(stats,
			fmt.Sprintf("Average reaction: %d ms", sum.AvgReaction.Milliseconds()),
			fmt.Sprintf("Best: %d ms", sum.BestReaction.Milliseconds()))
	}
	if len(stats) > 0 {
		lines = append(lines, strings.Join(stats, "      "))
	}
	if g.sess.LostEvents > 0 {
		lines = append(lines, fmt.Sprintf("(%d events not received; reaction stats are partial)", g.sess.LostEvents))
	}
	for i, l := range lines {
		g.say(dst, l, false, 26, ScreenW/2, 438+float64(i)*34, colText)
	}

	g.drawStartButton(dst, "PLAY AGAIN")
}

// drawButtons renders one bauble per arcade button, lit like the real LED.
// spacing is centre to centre.
func (g *Game) drawButtons(dst *ebiten.Image, buttons []arduino.Button, cy, r, spacing float32) {
	n := len(buttons)
	if n == 0 {
		return
	}
	x0 := float32(ScreenW)/2 - spacing*float32(n-1)/2
	pulse := 0.5 + 0.5*math.Sin(float64(time.Now().UnixMilli())/90)
	for i, b := range buttons {
		cx := x0 + spacing*float32(i)
		// Hanging cap and loop.
		drawRing(dst, cx, cy-r-14, 6, 3, colCap)
		vector.FillRect(dst, cx-11, cy-r-9, 22, 13, colCap, true)

		lit, dark := colGold, colBauble
		if i < len(buttonLit) {
			lit, dark = buttonLit[i], buttonDark[i]
		}
		if b.LED {
			for k := 3; k >= 1; k-- {
				drawDisc(dst, cx, cy, r+float32(k)*11, withAlpha(lit, 0.12+0.08*pulse))
			}
			drawDisc(dst, cx, cy, r, lit)
		} else {
			drawDisc(dst, cx, cy, r, dark)
		}
		// Shine.
		drawDisc(dst, cx-r*0.35, cy-r*0.38, r*0.2, withAlpha(colText, 0.55))

		ring := withAlpha(colText, 0.35)
		if b.Pressed {
			ring = colText
		}
		drawRing(dst, cx, cy, r, 4, ring)
	}
}

func (g *Game) drawFooter(dst *ebiten.Image, now time.Time) {
	vector.FillRect(dst, 0, ScreenH-40, ScreenW, 40, withAlpha(colShadow, 0.55), false)

	dot := colRed
	if g.online(now) {
		dot = colGreen
	}
	infoCol := colDim
	if g.mock != nil {
		dot, infoCol = colGold, colGold
	}
	info := g.statusText(now)
	drawDisc(dst, 24, ScreenH-20, 6, dot)
	g.drawText(dst, info, false, 16, 38, ScreenH-20, infoCol, text.AlignStart)

	if g.test != nil {
		g.drawText(dst, "F1 leave test mode  ·  ESC quit the game", false, 16, ScreenW-20, ScreenH-20, colDim, text.AlignEnd)
		return
	}
	sw, _ := text.Measure(info, g.fonts.face(false, 16), 0)
	g.drawMarquee(dst, now, g.marqueeText(now), 38+int(sw)+70, ScreenW-20)
}

// credit ends every marquee loop.
const credit = "Game was created by James in FOSM!"

// marqueeText is today's stats for the footer.
func (g *Game) marqueeText(now time.Time) string {
	d := g.today.Today(now)
	if d.Games == 0 {
		return "First game of the day! Press START and set today's top score   ·   Press the button when it lights up!   ·   " + credit
	}
	parts := []string{
		fmt.Sprintf("Top score today: %d", d.TopScore),
		fmt.Sprintf("Average score: %.1f", d.Average()),
		fmt.Sprintf("Games played today: %d", d.Games),
	}
	if d.BestReactionMs > 0 {
		parts = append(parts, fmt.Sprintf("Fastest hit today: %d ms", d.BestReactionMs))
	}
	parts = append(parts, "Can you beat the top score?", credit)
	return strings.Join(parts, "   ·   ")
}

// Marquee scroll speed and the space between repeats.
const (
	marqueePxPerSec = 70
	marqueeGap      = 160
)

// drawMarquee scrolls s right to left between x0 and x1 in the footer,
// repeating it without a break.
func (g *Game) drawMarquee(dst *ebiten.Image, now time.Time, s string, x0, x1 int) {
	if x1-x0 < 100 {
		return
	}
	clip := dst.SubImage(image.Rect(x0, ScreenH-40, x1, ScreenH)).(*ebiten.Image)
	tw, _ := text.Measure(s, g.fonts.face(false, 18), 0)
	period := int64(tw) + marqueeGap
	off := now.UnixMilli() * marqueePxPerSec / 1000 % period
	for x := float64(x0) - float64(off); x < float64(x1); x += float64(period) {
		g.drawText(clip, s, false, 18, x, ScreenH-20, colGold, text.AlignStart)
	}
}

func tint(dst *ebiten.Image, c color.RGBA, a float64) {
	vector.FillRect(dst, 0, 0, ScreenW, ScreenH, withAlpha(c, a), false)
}

// withAlpha returns c premultiplied to opacity a (0..1).
func withAlpha(c color.RGBA, a float64) color.RGBA {
	a = math.Max(0, math.Min(1, a))
	return color.RGBA{
		R: uint8(float64(c.R) * a), G: uint8(float64(c.G) * a),
		B: uint8(float64(c.B) * a), A: uint8(255 * a),
	}
}

func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

// popScale makes text burst in: 1.5× shrinking to 1× over the first
// 200 ms after t = 0.
func popScale(t time.Duration) float64 {
	const pop = 200 * time.Millisecond
	if t < 0 || t >= pop {
		return 1
	}
	return 1 + 0.5*(1-float64(t)/float64(pop))
}

// goShowFor is how long "GO!" stays up once play begins.
const goShowFor = 900 * time.Millisecond

// drawGo flashes "GO!" over the play screen as the game begins.
func (g *Game) drawGo(dst *ebiten.Image, now time.Time) {
	t := now.Sub(g.goAt)
	if g.goAt.IsZero() || t < 0 || t >= goShowFor {
		return
	}
	alpha := min(1, 3*(1-float64(t)/float64(goShowFor))) // fades over the last third
	g.outlinedFx(dst, "GO!", 200, ScreenW/2, 355, colGreen, popScale(t), alpha)
}

// drawEndCount shows the end-of-game 3, 2, 1 either side of the score,
// with a red pulse on each number.
func (g *Game) drawEndCount(dst *ebiten.Image, now time.Time) {
	n := g.endCount(now)
	if n == 0 {
		return
	}
	rem := g.sess.Remaining(now)
	into := time.Duration(n)*time.Second - rem // time since this number came up
	if f := 1 - float64(into)/float64(400*time.Millisecond); f > 0 {
		tint(dst, colRed, 0.16*f)
	}
	label := strconv.Itoa(n)
	sc := popScale(into)
	for _, dx := range []float64{-430, 430} {
		g.outlinedFx(dst, label, 170, ScreenW/2+dx, 355, colRed, sc, 1)
	}
}

// allDoneFor is how long the "ALL DONE!" burst covers the results.
const allDoneFor = 2400 * time.Millisecond

// confettiColours cycle through the burst's stars.
var confettiColours = []color.RGBA{colGold, litRed, litGreen, colText}

// drawAllDone plays the end-of-game burst over the results screen: the
// screen dims, "ALL DONE!" bounces in and confetti stars fly out and fall.
func (g *Game) drawAllDone(dst *ebiten.Image, now time.Time) {
	t := now.Sub(g.doneAt)
	if g.doneAt.IsZero() || t < 0 || t >= allDoneFor {
		return
	}
	sec := t.Seconds()
	fade := min(1, (allDoneFor-t).Seconds()/0.6) // fades over the last 0.6 s
	tint(dst, colShadow, 0.55*fade)

	const n = 36
	cx, cy := float64(ScreenW/2), 330.0
	for i := range n {
		ang := float64(i) * 2.399963 // golden angle: an even spread
		speed := 200 + 220*math.Mod(float64(i)*0.618034, 1)
		x := cx + math.Cos(ang)*speed*sec
		y := cy + math.Sin(ang)*speed*sec + 160*sec*sec // gravity
		r := float32(10 + 8*math.Mod(float64(i)*0.381966, 1))
		fillStar(dst, float32(x), float32(y), r, withAlpha(confettiColours[i%len(confettiColours)], fade))
	}

	// Bounce in: overshoot then settle over the first 450 ms.
	in := min(1, sec/0.45)
	sc := 1 + 0.25*math.Sin(in*math.Pi)*(1-in)*2
	if in < 1 {
		sc *= 0.4 + 0.6*in
	}
	g.outlinedFx(dst, "ALL DONE!", 130, cx, cy, colGold, sc, fade)
}
