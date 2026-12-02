package game

// Pre-rendered shapes. Ebiten's vector package tessellates every path on
// the CPU each time it is drawn, and a few hundred antialiased circles a
// frame (snow, stars, fairy lights) held the game to about 22 fps. Shapes
// drawn here once and then stamped with DrawImage batch into a handful of
// GPU draws instead.

import (
	"image/color"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"
)

// discR is the radius of the master disc; smaller discs are scaled down
// from it (Ebiten mipmaps when shrinking with FilterLinear).
const discR = 128

type spriteKey struct {
	kind string
	a, b float32
	c    color.RGBA
}

var sprites = map[spriteKey]*ebiten.Image{}

func sprite(k spriteKey, w, h int, paint func(*ebiten.Image)) *ebiten.Image {
	if img, ok := sprites[k]; ok {
		return img
	}
	img := ebiten.NewImage(w, h)
	paint(img)
	sprites[k] = img
	return img
}

// stamp draws img centred on (cx, cy), scaled by s and tinted with c (a
// premultiplied colour; white sprites take its colour exactly).
func stamp(dst, img *ebiten.Image, cx, cy, s float32, c color.Color) {
	b := img.Bounds()
	op := &ebiten.DrawImageOptions{Filter: ebiten.FilterLinear}
	op.GeoM.Translate(-float64(b.Dx())/2, -float64(b.Dy())/2)
	op.GeoM.Scale(float64(s), float64(s))
	op.GeoM.Translate(float64(cx), float64(cy))
	op.ColorScale.ScaleWithColor(c)
	dst.DrawImage(img, op)
}

// drawDisc is a filled, antialiased circle.
func drawDisc(dst *ebiten.Image, cx, cy, r float32, c color.Color) {
	img := sprite(spriteKey{kind: "disc"}, 2*discR+4, 2*discR+4, func(img *ebiten.Image) {
		vector.FillCircle(img, discR+2, discR+2, discR, color.White, true)
	})
	stamp(dst, img, cx, cy, r/discR, c)
}

// drawRing is a circle outline of radius r and line width w, drawn at its
// exact size so the line width stays crisp.
func drawRing(dst *ebiten.Image, cx, cy, r, w float32, c color.Color) {
	size := int(2*(r+w)) + 4
	img := sprite(spriteKey{kind: "ring", a: r, b: w}, size, size, func(img *ebiten.Image) {
		vector.StrokeCircle(img, float32(size)/2, float32(size)/2, r, w, color.White, true)
	})
	stamp(dst, img, cx, cy, 1, c)
}

// drawStarShape is a five-pointed star of outer radius r.
func drawStarShape(dst *ebiten.Image, cx, cy, r float32, c color.Color) {
	const sr = 32
	img := sprite(spriteKey{kind: "star"}, 2*sr+4, 2*sr+4, func(img *ebiten.Image) {
		fillStar(img, sr+2, sr+2, sr, color.White)
	})
	stamp(dst, img, cx, cy, r/sr, c)
}

// drawButtonShape is the START button's shadow, fill and outline, cached
// per fill colour.
func drawButtonShape(dst *ebiten.Image, r rect, fill color.RGBA) {
	const pad = 4
	w, h := float32(r.w), float32(r.h)
	img := sprite(spriteKey{kind: "button", a: w, b: h, c: fill}, r.w+2*pad+6, r.h+2*pad+7, func(img *ebiten.Image) {
		fillPath(img, roundRectPath(pad+5, pad+6, w, h, 26), withAlpha(colShadow, 0.5))
		p := roundRectPath(pad, pad, w, h, 26)
		fillPath(img, p, fill)
		op := &vector.DrawPathOptions{AntiAlias: true}
		op.ColorScale.ScaleWithColor(colText)
		vector.StrokePath(img, p, &vector.StrokeOptions{Width: 5}, op)
	})
	op := &ebiten.DrawImageOptions{}
	op.GeoM.Translate(float64(r.x-pad), float64(r.y-pad))
	dst.DrawImage(img, op)
}
