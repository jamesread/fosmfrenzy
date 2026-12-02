package game

import (
	"image/color"
	"math"
	"math/rand/v2"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"
)

// scene is the festive backdrop: a static layer (sky, moon, hills, trees,
// snowman) rendered once, plus animated stars, fairy lights and snow.
// Decorations stay at the screen edges so the centre is clear for the game.
type scene struct {
	static *ebiten.Image
	flakes []flake
	stars  []star
	t      float64 // seconds since start

	// Snowman mood, -1 (sad) to 1 (happiest). mood eases towards
	// targetMood so expressions change smoothly.
	mood, targetMood float64

	santa *santa
}

// setMood sets the snowman's target mood (-1..1).
func (s *scene) setMood(m float64) { s.targetMood = max(-1, min(1, m)) }

// The snowman stands left of the gameplay button row (draw.go), so his
// face stays visible during play.
const snowmanX, snowmanBase = 220, 688

type flake struct{ x, y, r, speed, phase, drift float32 }
type star struct{ x, y, r, phase float32 }

var (
	colSkyTop    = color.RGBA{0x0a, 0x16, 0x38, 0xff}
	colSkyBottom = color.RGBA{0x2d, 0x4f, 0x91, 0xff}
	colMoon      = color.RGBA{0xff, 0xf6, 0xd5, 0xff}
	colSnowBack  = color.RGBA{0xd8, 0xe6, 0xf7, 0xff}
	colSnow      = color.RGBA{0xff, 0xff, 0xff, 0xff}
	colSnowShade = color.RGBA{0xc6, 0xd7, 0xee, 0xff}
	colTree      = color.RGBA{0x2e, 0x8b, 0x3d, 0xff}
	colTreeDark  = color.RGBA{0x22, 0x6e, 0x30, 0xff}
	colTrunk     = color.RGBA{0x6b, 0x42, 0x26, 0xff}
	colWire      = color.RGBA{0x1b, 0x3d, 0x24, 0xff}
	colCarrot    = color.RGBA{0xff, 0x8a, 0x1f, 0xff}
	colCoal      = color.RGBA{0x22, 0x22, 0x2a, 0xff}
	colScarf     = color.RGBA{0xe5, 0x39, 0x35, 0xff}
)

// Bauble and fairy-light colours.
var festive = []color.RGBA{
	{0xe5, 0x39, 0x35, 0xff}, // red
	{0xff, 0xd5, 0x4a, 0xff}, // gold
	{0x43, 0xa0, 0xff, 0xff}, // blue
	{0x49, 0xd1, 0x7a, 0xff}, // green
	{0xff, 0x6f, 0xc8, 0xff}, // pink
}

func newScene() *scene {
	rng := rand.New(rand.NewPCG(12, 25)) // fixed seed: same sky every run
	s := &scene{santa: newSanta(0)}
	for range 70 {
		s.stars = append(s.stars, star{
			x:     rng.Float32() * ScreenW,
			y:     rng.Float32() * 420,
			r:     0.8 + rng.Float32()*1.8,
			phase: rng.Float32() * 2 * math.Pi,
		})
	}
	for range 150 {
		s.flakes = append(s.flakes, flake{
			x:     rng.Float32() * ScreenW,
			y:     rng.Float32() * ScreenH,
			r:     1.5 + rng.Float32()*2.8,
			speed: 25 + rng.Float32()*45,
			phase: rng.Float32() * 2 * math.Pi,
			drift: 10 + rng.Float32()*25,
		})
	}
	return s
}

// update advances the animation by one tick.
func (s *scene) update() {
	const dt = 1.0 / 60
	s.t += dt
	s.mood += (s.targetMood - s.mood) * 0.08
	s.santa.update(s.t, dt)
	for i := range s.flakes {
		f := &s.flakes[i]
		f.y += f.speed * dt
		f.x += float32(math.Sin(s.t*0.9+float64(f.phase))) * f.drift * dt
		if f.y > ScreenH+6 {
			f.y = -6
			f.x = float32(math.Mod(float64(f.x)+397, ScreenW)) // pseudo-random respawn
		}
	}
}

func (s *scene) draw(dst *ebiten.Image) {
	if s.static == nil {
		s.static = ebiten.NewImage(ScreenW, ScreenH)
		drawStatic(s.static)
		drawFairyWire(s.static)
	}
	dst.DrawImage(s.static, nil)
	s.drawMood(dst)

	for _, st := range s.stars {
		a := 0.45 + 0.55*math.Sin(s.t*2+float64(st.phase))
		drawDisc(dst, st.x, st.y, st.r, withAlpha(colMoon, math.Max(0.15, a)))
	}
	s.drawFairyLights(dst)
	s.santa.draw(dst, s.t)
	for _, f := range s.flakes {
		drawDisc(dst, f.x, f.y, f.r, withAlpha(colSnow, 0.85))
	}
}

// fairyWireY is the height of the fairy-light wire, which hangs in swags.
func fairyWireY(x float64) float64 {
	const swag, sag, top = 320.0, 26.0, 6.0
	u := math.Mod(x, swag) / swag
	return top + sag*4*u*(1-u)
}

// drawFairyWire draws the wire (it never moves, so it is in the static
// background).
func drawFairyWire(img *ebiten.Image) {
	for x := 0.0; x < ScreenW; x += 8 {
		vector.StrokeLine(img, float32(x), float32(fairyWireY(x)), float32(x+8), float32(fairyWireY(x+8)), 3, colWire, true)
	}
}

// drawFairyLights draws the blinking bulbs along the wire.
func (s *scene) drawFairyLights(dst *ebiten.Image) {
	wireY := fairyWireY
	step := int(s.t * 2.5)
	for i, x := 0, 20.0; x < ScreenW; i, x = i+1, x+40 {
		c := festive[i%len(festive)]
		y := float32(wireY(x)) + 10
		on := (i+step)%3 != 0
		if on {
			drawDisc(dst, float32(x), y, 15, withAlpha(c, 0.25))
			drawDisc(dst, float32(x), y, 7, c)
		} else {
			drawDisc(dst, float32(x), y, 7, darken(c, 0.45))
		}
		vector.FillRect(dst, float32(x)-3, y-11, 6, 5, colWire, false)
	}
}

func drawStatic(img *ebiten.Image) {
	// Sky gradient.
	for y := 0; y < ScreenH; y += 4 {
		vector.FillRect(img, 0, float32(y), ScreenW, 4, lerpColor(colSkyTop, colSkyBottom, float64(y)/ScreenH), false)
	}

	// Moon with a soft glow.
	for k := 4; k >= 1; k-- {
		vector.FillCircle(img, 1175, 125, 40+float32(k)*14, withAlpha(colMoon, 0.06), true)
	}
	vector.FillCircle(img, 1175, 125, 40, colMoon, true)
	vector.FillCircle(img, 1162, 115, 7, color.RGBA{0xee, 0xe3, 0xbd, 0xff}, true)
	vector.FillCircle(img, 1188, 138, 5, color.RGBA{0xee, 0xe3, 0xbd, 0xff}, true)

	// Distant snowy hills, then the near snow bank.
	vector.FillCircle(img, 180, 1010, 430, colSnowBack, true)
	vector.FillCircle(img, 720, 1080, 470, colSnowBack, true)
	vector.FillCircle(img, 1180, 1010, 420, colSnowBack, true)

	drawTree(img, 115, 690, 290)
	drawTree(img, 1175, 690, 300)
	drawTree(img, 1045, 700, 180)
	drawSnowman(img, snowmanX, snowmanBase)

	vector.FillCircle(img, 120, 1060, 380, colSnow, true)
	vector.FillCircle(img, 640, 1200, 540, colSnow, true)
	vector.FillCircle(img, 1160, 1060, 380, colSnow, true)
}

func drawTree(img *ebiten.Image, cx, base, h float32) {
	w := h * 0.62
	vector.FillRect(img, cx-w*0.08, base-h*0.14, w*0.16, h*0.14, colTrunk, true)

	var topY float32
	for i := range 3 {
		fi := float32(i)
		bottom := base - h*0.1 - fi*h*0.24
		top := bottom - h*0.42
		half := w / 2 * (1 - fi*0.24)
		fillTriangle(img, cx, top, cx-half, bottom, cx+half, bottom, colTree)
		// Darker right side gives a little depth.
		fillTriangle(img, cx, top, cx, bottom, cx+half, bottom, colTreeDark)
		// Snow along the bottom of each tier.
		vector.FillRect(img, cx-half+4, bottom-4, half*2-8, 5, withAlpha(colSnow, 0.8), true)

		for j, off := range []float32{-0.55, 0, 0.55} {
			c := festive[(i*3+j)%len(festive)]
			vector.FillCircle(img, cx+half*off, bottom-12-float32(j%2)*10, 6, c, true)
		}
		topY = top
	}
	fillStar(img, cx, topY-2, 17, festive[1])
}

func drawSnowman(img *ebiten.Image, x, b float32) {
	for _, c := range []struct{ y, r float32 }{{b - 40, 40}, {b - 100, 29}, {b - 148, 22}} {
		vector.FillCircle(img, x, c.y, c.r, colSnow, true)
		vector.StrokeCircle(img, x, c.y, c.r, 2, colSnowShade, true)
	}
	// Twig arms.
	vector.StrokeLine(img, x-26, b-104, x-62, b-132, 4, colTrunk, true)
	vector.StrokeLine(img, x+26, b-104, x+62, b-130, 4, colTrunk, true)
	// Face, buttons, nose.
	vector.FillCircle(img, x-7, b-154, 3.2, colCoal, true)
	vector.FillCircle(img, x+7, b-154, 3.2, colCoal, true)
	for _, y := range []float32{b - 112, b - 97, b - 82} {
		vector.FillCircle(img, x, y, 3.5, colCoal, true)
	}
	fillTriangle(img, x, b-150, x+22, b-146, x, b-142, colCarrot)
	// The mouth is drawn live by scene.drawMood. Scarf and hat.
	vector.FillRect(img, x-23, b-131, 46, 9, colScarf, true)
	vector.FillRect(img, x+7, b-131, 10, 28, colScarf, true)
	vector.FillRect(img, x-28, b-170, 56, 7, colCoal, true)
	vector.FillRect(img, x-18, b-204, 36, 36, colCoal, true)
	vector.FillRect(img, x-18, b-180, 36, 7, colScarf, true)
}

// drawMood draws the snowman's coal-dot mouth: a straight line when
// neutral, corners up for happy, corners down for sad. Rosy cheeks fade in
// as he gets happier.
func (s *scene) drawMood(dst *ebiten.Image) {
	const x, cy = snowmanX, snowmanBase - 137
	m := float32(s.mood)

	if m > 0 {
		pink := withAlpha(color.RGBA{0xff, 0x8a, 0xa8, 0xff}, float64(m)*0.75)
		drawDisc(dst, x-14, cy-6, 4.5, pink)
		drawDisc(dst, x+14, cy-6, 4.5, pink)
	}

	// Seven dots; at full mood the corners sit about 8 px above (or below)
	// the middle dot, enough to read from across a room.
	for i := -3; i <= 3; i++ {
		fi := float32(i)
		y := cy - m*0.85*(fi*fi-3)
		drawDisc(dst, x+fi*3.8, y, 1.9, colCoal)
	}
}

func fillTriangle(img *ebiten.Image, x0, y0, x1, y1, x2, y2 float32, c color.Color) {
	var p vector.Path
	p.MoveTo(x0, y0)
	p.LineTo(x1, y1)
	p.LineTo(x2, y2)
	p.Close()
	fillPath(img, &p, c)
}

func fillStar(img *ebiten.Image, cx, cy, r float32, c color.Color) {
	var p vector.Path
	for k := range 10 {
		rad := r
		if k%2 == 1 {
			rad = r * 0.45
		}
		a := -math.Pi/2 + float64(k)*math.Pi/5
		x, y := cx+rad*float32(math.Cos(a)), cy+rad*float32(math.Sin(a))
		if k == 0 {
			p.MoveTo(x, y)
		} else {
			p.LineTo(x, y)
		}
	}
	p.Close()
	fillPath(img, &p, c)
}

func fillPath(img *ebiten.Image, p *vector.Path, c color.Color) {
	op := &vector.DrawPathOptions{AntiAlias: true}
	op.ColorScale.ScaleWithColor(c)
	vector.FillPath(img, p, &vector.FillOptions{}, op)
}

func roundRectPath(x, y, w, h, r float32) *vector.Path {
	var p vector.Path
	p.MoveTo(x+r, y)
	p.LineTo(x+w-r, y)
	p.ArcTo(x+w, y, x+w, y+r, r)
	p.LineTo(x+w, y+h-r)
	p.ArcTo(x+w, y+h, x+w-r, y+h, r)
	p.LineTo(x+r, y+h)
	p.ArcTo(x, y+h, x, y+h-r, r)
	p.LineTo(x, y+r)
	p.ArcTo(x, y, x+r, y, r)
	p.Close()
	return &p
}

func lerpColor(a, b color.RGBA, t float64) color.RGBA {
	l := func(x, y uint8) uint8 { return uint8(float64(x) + (float64(y)-float64(x))*t) }
	return color.RGBA{l(a.R, b.R), l(a.G, b.G), l(a.B, b.B), 0xff}
}

func darken(c color.RGBA, f float64) color.RGBA {
	return color.RGBA{uint8(float64(c.R) * f), uint8(float64(c.G) * f), uint8(float64(c.B) * f), c.A}
}
