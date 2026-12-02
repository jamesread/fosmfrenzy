package game

import (
	"image/color"
	"math"
	"math/rand/v2"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"
)

// Easter egg: Santa's sleigh flies across the sky now and then. It is pure
// decoration, drawn behind the UI, and has no effect on the game.

const (
	sleighW, sleighH = 320, 110
	sleighScale      = 0.85

	santaFirstMin, santaFirstMax = 10.0, 40.0 // seconds after launch
	santaGapMin, santaGapMax     = 25.0, 75.0 // seconds between flights
	santaSpeedMin, santaSpeedMax = 170.0, 230.0
	santaTopMin, santaTopMax     = 55.0, 200.0
)

// Sprite-space position of Rudolph's nose and the sleigh's tail, used to
// place the glow and sparkle trail on screen.
const (
	noseX, noseY   = 303, 37
	trailX, trailY = 6, 88
)

var (
	colSantaRed = color.RGBA{0xd6, 0x28, 0x28, 0xff}
	colSkin     = color.RGBA{0xf6, 0xc9, 0xa4, 0xff}
	colReindeer = color.RGBA{0x8b, 0x5a, 0x2b, 0xff}
	colAntler   = color.RGBA{0x5a, 0x3a, 0x1c, 0xff}
	colSack     = color.RGBA{0x9c, 0x6b, 0x3c, 0xff}
	colRudolph  = color.RGBA{0xff, 0x2a, 0x2a, 0xff}
)

type sparkle struct{ x, y, life float32 }

type santa struct {
	rng    *rand.Rand
	sprite *ebiten.Image

	active bool
	x, top float32
	dir    float32 // +1 flies right, -1 flies left
	speed  float32
	nextAt float64 // scene time of the next flight

	sparkles []sparkle
}

func newSanta(now float64) *santa {
	seed := uint64(time.Now().UnixNano())
	s := &santa{rng: rand.New(rand.NewPCG(seed, seed>>17|1))}
	s.nextAt = now + s.between(santaFirstMin, santaFirstMax)
	return s
}

func (s *santa) between(lo, hi float64) float64 { return lo + s.rng.Float64()*(hi-lo) }

// summon schedules a flight almost immediately (for the -santa flag).
func (s *santa) summon(now float64) { s.nextAt = now + 0.3 }

func (s *santa) launch() {
	s.active = true
	s.dir = 1
	if s.rng.IntN(2) == 0 {
		s.dir = -1
	}
	s.speed = float32(s.between(santaSpeedMin, santaSpeedMax))
	s.top = float32(s.between(santaTopMin, santaTopMax))
	width := float32(sleighW * sleighScale)
	if s.dir > 0 {
		s.x = -width - 20
	} else {
		s.x = ScreenW + 20
	}
}

func (s *santa) update(now, dt float64) {
	if !s.active && now >= s.nextAt {
		s.launch()
	}
	if s.active {
		s.x += s.dir * s.speed * float32(dt)
		geo := s.geoM(now)
		for range 2 {
			tx, ty := geo.Apply(trailX, trailY)
			s.sparkles = append(s.sparkles, sparkle{
				x:    float32(tx) + float32(s.rng.NormFloat64()*4),
				y:    float32(ty) + float32(s.rng.NormFloat64()*4),
				life: 1,
			})
		}
		width := float32(sleighW * sleighScale)
		if (s.dir > 0 && s.x > ScreenW+20) || (s.dir < 0 && s.x < -width-20) {
			s.active = false
			s.nextAt = now + s.between(santaGapMin, santaGapMax)
		}
	}

	live := s.sparkles[:0]
	for _, p := range s.sparkles {
		p.life -= float32(dt / 1.4)
		p.y += float32(dt * 18) // drift down like glitter
		if p.life > 0 {
			live = append(live, p)
		}
	}
	s.sparkles = live
}

// geoM maps sprite space to the screen: scale, flip for direction, and a
// gentle bob and tilt so the team looks like it is riding the wind.
func (s *santa) geoM(now float64) ebiten.GeoM {
	var g ebiten.GeoM
	g.Translate(-sleighW/2, -sleighH/2)
	g.Rotate(0.05 * math.Sin(now*2.2))
	if s.dir < 0 {
		g.Scale(-sleighScale, sleighScale)
	} else {
		g.Scale(sleighScale, sleighScale)
	}
	width := float64(sleighW * sleighScale)
	g.Translate(float64(s.x)+width/2, float64(s.top)+8*math.Sin(now*3)+sleighH*sleighScale/2)
	return g
}

func (s *santa) draw(dst *ebiten.Image, now float64) {
	for _, p := range s.sparkles {
		c := colGold
		if int(p.x)%3 == 0 {
			c = colText
		}
		drawStarShape(dst, p.x, p.y, 2+3*p.life, withAlpha(c, float64(p.life)))
	}
	if !s.active {
		return
	}
	if s.sprite == nil {
		s.sprite = ebiten.NewImage(sleighW, sleighH)
		drawSleigh(s.sprite)
	}
	geo := s.geoM(now)
	op := &ebiten.DrawImageOptions{GeoM: geo}
	op.Filter = ebiten.FilterLinear
	dst.DrawImage(s.sprite, op)

	// Rudolph's nose glows and pulses.
	nx, ny := geo.Apply(noseX, noseY)
	pulse := 0.5 + 0.5*math.Sin(now*8)
	drawDisc(dst, float32(nx), float32(ny), float32(9+5*pulse), withAlpha(colRudolph, 0.25+0.2*pulse))
	drawDisc(dst, float32(nx), float32(ny), 4.5, colRudolph)
}

// drawSleigh paints the sleigh team facing right into the sprite.
func drawSleigh(img *ebiten.Image) {
	// Reins from Santa's hands to both reindeer.
	vector.StrokeLine(img, 98, 50, 172, 62, 2, colAntler, true)
	vector.StrokeLine(img, 172, 62, 252, 62, 2, colAntler, true)

	drawReindeer(img, 150)
	drawReindeer(img, 230)

	// Sack of presents.
	vector.FillCircle(img, 28, 50, 21, colSack, true)
	vector.FillRect(img, 22, 26, 12, 8, colSack, true)
	vector.FillRect(img, 20, 32, 16, 4, colGold, true)

	// Santa.
	vector.FillCircle(img, 60, 56, 18, colSantaRed, true)
	vector.FillRect(img, 44, 58, 32, 5, colCoal, true) // belt
	vector.FillRect(img, 57, 57, 7, 7, colGold, true)  // buckle
	vector.StrokeLine(img, 66, 52, 98, 50, 7, colSantaRed, true)
	vector.FillCircle(img, 98, 50, 4, colText, true) // glove
	vector.FillCircle(img, 63, 33, 10, colSkin, true)
	vector.FillCircle(img, 63, 43, 10, colText, true) // beard
	vector.FillCircle(img, 70, 40, 5, colText, true)
	vector.FillCircle(img, 67, 31, 1.8, colCoal, true)
	vector.FillCircle(img, 72, 34, 2.4, color.RGBA{0xf2, 0x9a, 0x8a, 0xff}, true) // nose
	fillTriangle(img, 52, 28, 74, 27, 42, 12, colSantaRed)                        // hat
	vector.FillRect(img, 51, 24, 25, 6, colText, true)
	vector.FillCircle(img, 42, 12, 4.5, colText, true)

	// Sleigh body, trim and runner.
	var body = []float32{6, 52, 100, 52, 108, 60, 98, 80, 14, 80, 4, 64}
	var p vector.Path
	p.MoveTo(body[0], body[1])
	for i := 2; i < len(body); i += 2 {
		p.LineTo(body[i], body[i+1])
	}
	p.Close()
	fillPath(img, &p, colSantaRed)
	vector.FillRect(img, 8, 52, 94, 6, colGold, true)
	vector.StrokeLine(img, 26, 80, 26, 94, 3, colGold, true)
	vector.StrokeLine(img, 82, 80, 82, 94, 3, colGold, true)
	vector.StrokeLine(img, 4, 94, 104, 94, 4, colGold, true)
	vector.StrokeCircle(img, 106, 88, 6, 3, colGold, true)
}

func drawReindeer(img *ebiten.Image, x0 float32) {
	// Galloping legs: front reach forward, back kick out.
	for _, l := range [][4]float32{
		{44, 72, 58, 88}, {38, 72, 48, 92}, {10, 72, -2, 88}, {16, 72, 4, 92},
	} {
		vector.StrokeLine(img, x0+l[0], l[1], x0+l[2], l[3], 4, colAntler, true)
	}
	fillPath(img, roundRectPath(x0, 54, 54, 22, 11), colReindeer)
	vector.FillCircle(img, x0+2, 58, 4, colText, true) // tail
	vector.StrokeLine(img, x0+44, 60, x0+58, 38, 10, colReindeer, true)
	vector.FillCircle(img, x0+60, 34, 9, colReindeer, true)
	vector.FillCircle(img, x0+68, 38, 5.5, colReindeer, true)
	vector.FillCircle(img, x0+62, 31, 1.8, colCoal, true)
	vector.FillCircle(img, x0+54, 30, 3, colReindeer, true) // ear

	// Antlers.
	vector.StrokeLine(img, x0+56, 27, x0+50, 11, 3, colAntler, true)
	vector.StrokeLine(img, x0+52, 18, x0+44, 13, 3, colAntler, true)
	vector.StrokeLine(img, x0+61, 27, x0+66, 11, 3, colAntler, true)
	vector.StrokeLine(img, x0+64, 18, x0+71, 14, 3, colAntler, true)

	// Harness with a bell.
	vector.StrokeLine(img, x0+22, 54, x0+22, 76, 3, colSantaRed, true)
	vector.FillCircle(img, x0+22, 79, 3.5, colGold, true)
}
