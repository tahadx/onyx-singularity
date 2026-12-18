// Command singularity draws a live black hole with a swirling accretion disk,
// a photon ring, drifting sparks, and a field of stars. Space pauses, left and
// right tilt the disk, p changes the palette, a click sends a pulse through
// the disk, and q quits.
package main

import (
	"context"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/tahadx/onyx"
)

// Scene coordinates are centered on the hole: one unit is half the terminal
// height (2H braille dots), so dots stay roughly square on a cell grid.
const (
	fps        = 30
	tau        = 2 * math.Pi
	diskAngle  = -0.18
	coreRadius = 0.190
	ringRadius = 0.212
	innerDisk  = 0.240
	outerDisk  = 0.940
	pulseLife  = 1.25
)

// vec is a linear RGB color with components in 0..1.
type vec struct{ r, g, b float64 }

func (c vec) mul(k float64) vec { return vec{c.r * k, c.g * k, c.b * k} }

func mix(a, b vec, t float64) vec {
	return vec{a.r + (b.r-a.r)*t, a.g + (b.g-a.g)*t, a.b + (b.b-a.b)*t}
}

func clamp(v, lo, hi float64) float64 { return min(max(v, lo), hi) }

func smoothstep(e0, e1, x float64) float64 {
	t := clamp((x-e0)/(e1-e0), 0, 1)
	return t * t * (3 - 2*t)
}

func hexColor(s string) vec {
	n, err := strconv.ParseUint(strings.TrimPrefix(s, "#"), 16, 32)
	if err != nil {
		panic("singularity: invalid color " + strconv.Quote(s))
	}
	return vec{float64(n>>16&0xff) / 255, float64(n>>8&0xff) / 255, float64(n&0xff) / 255}
}

func (c vec) onyx() onyx.Color {
	return onyx.RGB(to8(c.r), to8(c.g), to8(c.b))
}

func to8(v float64) uint8 { return uint8(clamp(v, 0, 1)*255 + 0.5) }

type palette struct {
	name  string
	ramp  [5]vec // hot inner disk to cool outer rim
	ring  vec
	spark vec
}

func (p palette) diskColor(u float64) vec {
	x := clamp(u, 0, 1) * 4
	i := min(int(x), 3)
	return mix(p.ramp[i], p.ramp[i+1], x-float64(i))
}

var palettes = []palette{
	{
		name: "OBSIDIAN",
		ramp: [5]vec{
			hexColor("#fff8e7"), hexColor("#ffd166"), hexColor("#ff8a3d"),
			hexColor("#e0447c"), hexColor("#4b4fe0"),
		},
		ring:  hexColor("#9be9ff"),
		spark: hexColor("#fff3cf"),
	},
	{
		name: "AURORA",
		ramp: [5]vec{
			hexColor("#f4fffb"), hexColor("#7cffcb"), hexColor("#1fd1b2"),
			hexColor("#2f9bff"), hexColor("#7b4dff"),
		},
		ring:  hexColor("#e6ffba"),
		spark: hexColor("#eafff4"),
	},
	{
		name: "INFERNO",
		ramp: [5]vec{
			hexColor("#fff6e0"), hexColor("#ffd166"), hexColor("#ff7a33"),
			hexColor("#f03e3e"), hexColor("#8e1b5b"),
		},
		ring:  hexColor("#ffd9a0"),
		spark: hexColor("#fff0c2"),
	},
}

// hash maps an integer to a stable pseudo-random number in [0, 1).
func hash(n uint32) float64 {
	n ^= n >> 16
	n *= 0x7feb352d
	n ^= n >> 15
	n *= 0x846ca68b
	n ^= n >> 16
	return float64(n) / (1 << 32)
}

var (
	brailleDots   = [4][2]uint8{{0, 3}, {1, 4}, {2, 5}, {6, 7}}
	brailleGlyphs [256]string
	bayer         = [4][2]float64{{0.5, 4.5}, {6.5, 2.5}, {3.5, 7.5}, {1.5, 5.5}}
)

func init() {
	for i := range brailleGlyphs {
		brailleGlyphs[i] = string(rune(0x2800 + i))
	}
}

type scratch struct {
	w, h               int
	glBits             []byte
	glR, glG, glB, glW []float64
	px, py             []float64 // normalized coordinates of each braille dot
}

func (s *scratch) prepare(w, h int) {
	if s.w != w || s.h != h {
		s.w, s.h = w, h
		n := w * h
		s.glBits = make([]byte, n)
		s.glR = make([]float64, n)
		s.glG = make([]float64, n)
		s.glB = make([]float64, n)
		s.glW = make([]float64, n)
		s.px = make([]float64, 2*w)
		s.py = make([]float64, 4*h)
		for i := range s.px {
			s.px[i] = (float64(i) + 0.5 - float64(w)) / (2 * float64(h))
		}
		for i := range s.py {
			s.py[i] = 1 - (float64(i)+0.5)/(2*float64(h))
		}
		return
	}
	clear(s.glBits)
	clear(s.glR)
	clear(s.glG)
	clear(s.glB)
	clear(s.glW)
}

type renderer struct {
	sc    *scratch
	buf   *onyx.Buffer
	area  onyx.Rect
	bg    onyx.Color
	pal   palette
	t     float64
	incl  float64
	cosA  float64
	sinA  float64
	scale float64

	pulseAmp       float64
	pulseX, pulseY float64
	pulseR, pulseW float64
}

func (r *renderer) addGlow(dx, dy, weight float64, c vec) {
	sc := r.sc
	ix := int(math.Floor(dx*r.scale + float64(sc.w)))
	iy := int(math.Floor(2*float64(sc.h) - dy*r.scale))
	if ix < 0 || ix >= 2*sc.w || iy < 0 || iy >= 4*sc.h {
		return
	}
	idx := (iy/4)*sc.w + ix/2
	sc.glBits[idx] |= 1 << brailleDots[iy&3][ix&1]
	sc.glR[idx] += c.r * weight
	sc.glG[idx] += c.g * weight
	sc.glB[idx] += c.b * weight
	sc.glW[idx] += weight
}

func (r *renderer) drawStars() {
	sc := r.sc
	aspect := float64(sc.w) / (2 * float64(sc.h))
	count := min(max(sc.w*sc.h/40, 40), 380)
	for i := range count {
		s := uint32(i)*17 + 5
		x := (2*hash(s+1) - 1) * aspect
		y := 2*hash(s+2) - 1
		if x*x+y*y < coreRadius*coreRadius*1.16 {
			continue // hidden by the shadow
		}
		// Keep the HUD rows and their outer margin free of stars.
		edge := 1
		if sc.h >= 12 {
			edge = 2
		}
		row := (1-y)*float64(sc.h)/2 - 0.5
		if row < float64(edge) || row > float64(sc.h-1-edge) {
			continue
		}
		phase := tau * hash(s+3)
		twinkle := 0.5 + 0.5*math.Sin(r.t*(0.5+2.2*hash(s+4))+phase)
		bright := 0.30 + 0.70*math.Pow(twinkle, 4)
		if hash(s+5) > 0.86 {
			bright = min(1, bright*1.25+0.15)
		}
		cool := mix(vec{0.72, 0.82, 1.0}, r.pal.spark, 0.20+0.55*hash(s+6))
		r.addGlow(x, y, 2.2*bright, cool.mul(0.42+0.58*bright))
	}
}

// drawSparks puts a handful of bright, short-tailed motes in orbit inside the
// disk. Their radii, speeds, and phases are hashed, so no state is needed.
func (r *renderer) drawSparks() {
	for i := range 46 {
		s := uint32(i)*23 + 101
		rad := innerDisk*1.2 + hash(s+1)*(outerDisk*0.92-innerDisk*1.2)
		phase := tau * hash(s+2)
		spin := 1.35 * math.Pow(innerDisk/rad, 1.05) * (0.7 + 0.6*hash(s+3))
		ang := phase + spin*r.t
		tw := 0.62 + 0.38*math.Sin(r.t*(1.5+3*hash(s+4))+phase*4)
		for k := range 3 {
			a := ang - float64(k)*0.055
			qx := rad * math.Cos(a)
			qy := r.incl * rad * math.Sin(a)
			dx := r.cosA*qx - r.sinA*qy
			dy := r.sinA*qx + r.cosA*qy
			if dx*dx+dy*dy <= coreRadius*coreRadius {
				continue
			}
			fade := 1 - 0.34*float64(k)
			if k == 0 {
				r.addGlow(dx, dy, 4.2*tw, mix(r.pal.spark, r.pal.ramp[0], 0.45))
			} else {
				r.addGlow(dx, dy, 2.0*fade*tw, r.pal.spark.mul(0.45+0.55*fade))
			}
		}
	}
}

// sample returns the light intensity and color at one braille dot.
func (r *renderer) sample(dx, dy float64) (float64, vec) {
	rs := math.Sqrt(dx*dx + dy*dy)
	if rs < coreRadius {
		return 0, vec{}
	}
	pal := r.pal
	var v float64
	var c vec

	// Accretion disk: two density-wave spiral arms with finer trailing arms
	// and co-rotating plasma spokes.
	if rs < outerDisk {
		qx := r.cosA*dx + r.sinA*dy
		qy := (-r.sinA*dx + r.cosA*dy) / r.incl
		rad := math.Sqrt(qx*qx + qy*qy)
		if rad > innerDisk*0.95 && rad < outerDisk {
			u := clamp((rad-innerDisk)/(outerDisk-innerDisk), 0, 1)
			env := smoothstep(-0.035, 0.045, u) * (1 - smoothstep(0.58, 1.0, u)) * (1 - 0.32*u)
			if env > 0.002 {
				ang := math.Atan2(qy, qx)
				lr := math.Log(rad / innerDisk)
				armA := 0.5 + 0.5*math.Cos(2*(ang-0.52*r.t)+6.8*lr+0.50*math.Sin(3*ang+0.8*r.t+1.6*lr))
				armA = smoothstep(0.12, 0.86, armA)
				armB := 0.5 + 0.5*math.Cos(3*(ang-0.35*r.t)+10.5*lr+2.1)
				armC := 0.5 + 0.5*math.Cos(5*(ang-0.42*r.t)+14.0*lr+0.5)
				spokes := 0.5 + 0.5*math.Cos(11*(ang-0.50*r.t)+2.4*lr+1.3*math.Sin(2*ang+0.5*r.t))
				density := armA*(0.68+0.17*armB+0.09*armC) + 0.17*spokes*(0.22+0.78*armA) + 0.05
				beam := 0.78 - 0.28*math.Cos(ang-0.2)
				v = env * density * beam * 1.75
				c = pal.diskColor(u)
				heat := smoothstep(0.55, 1.15, v) * (1 - 0.5*u)
				c = mix(c, pal.ramp[0], 0.65*heat)
			}
		}
	}

	// The far side of the disk, lensed over the top and under the bottom of
	// the shadow, forms a glowing arch around the hole.
	if rs > ringRadius && rs < 0.52 {
		a := math.Atan2(dy, dx)
		lobe := math.Abs(math.Sin(a - diskAngle))
		arcR := 0.296 + 0.054*lobe
		q := (rs - arcR) / (0.022 + 0.027*lobe)
		arc := math.Exp(-q*q) * (0.10 + 0.90*math.Pow(lobe, 1.8))
		tex := 0.72 + 0.28*math.Sin(11*a+0.55*r.t+1.5*math.Sin(5*a-0.7*r.t))
		av := arc * tex * 1.45
		if av > 0.04 {
			ac := pal.diskColor(0.14 + 0.45*clamp((rs-ringRadius)/0.18, 0, 1))
			ac = mix(ac, pal.ramp[0], 0.35*arc)
			if v < 0.03 {
				v, c = av, ac
			} else {
				c = mix(c, ac, clamp(av, 0, 1)*0.85)
				v = max(v, av) + 0.22*min(v, av)
			}
		}
	}

	// Photon ring, a faint outer halo, and a soft corona.
	if rs < 0.5 {
		d := rs - ringRadius
		q := d / 0.011
		ring := math.Exp(-q * q)
		q2 := (rs - ringRadius*1.07) / 0.026
		halo := 0.20 * math.Exp(-q2*q2)
		glow := 0.0
		if d > 0 {
			glow = 0.16 * math.Exp(-d/0.075)
		}
		rr := (ring + halo + glow) * (0.88 + 0.12*math.Sin(2*math.Atan2(dy, dx)+0.35*r.t))
		if rr > 0.02 {
			rv := rr * 1.4
			rc := mix(pal.ring, pal.ramp[0], 0.35*min(ring, 1))
			if v < 0.03 {
				v, c = rv, rc
			} else {
				c = mix(c, rc, clamp(rr, 0, 1)*0.9)
				v = max(v, rv)
			}
		}
	}

	// A click sends a bright ripple outward through the disk.
	if r.pulseAmp > 0 {
		q := (math.Sqrt((dx-r.pulseX)*(dx-r.pulseX)+(dy-r.pulseY)*(dy-r.pulseY)) - r.pulseR) / r.pulseW
		w := r.pulseAmp * math.Exp(-q*q)
		if w > 0.015 {
			pc := mix(pal.ring, pal.ramp[0], 0.45)
			if w*0.95 > v {
				v, c = w*0.95, pc
			} else {
				c = mix(c, pc, 0.6*w)
				v += 0.35 * w
			}
		}
	}
	return v, c
}

func (r *renderer) drawField() {
	sc := r.sc
	for cy := range sc.h {
		for cx := range sc.w {
			idx := cy*sc.w + cx
			bits := sc.glBits[idx]
			sr, sg, sb, sw := sc.glR[idx], sc.glG[idx], sc.glB[idx], sc.glW[idx]
			for sy := range 4 {
				dy := sc.py[cy*4+sy]
				for sx := range 2 {
					v, c := r.sample(sc.px[cx*2+sx], dy)
					if v > bayer[sy][sx]/8 {
						bits |= 1 << brailleDots[sy][sx]
						w := v * v
						sr += c.r * w
						sg += c.g * w
						sb += c.b * w
						sw += w
					}
				}
			}
			if bits == 0 || sw == 0 {
				continue
			}
			r.buf.Put(r.area.X+cx, r.area.Y+cy, onyx.Cell{
				Sym: brailleGlyphs[bits],
				Style: onyx.Style{
					FG: vec{sr / sw, sg / sw, sb / sw}.onyx(),
					BG: r.bg,
				},
			})
		}
	}
}

type app struct {
	clock   float64
	last    time.Duration
	paused  bool
	palette int
	incl    float64
	pulseAt float64
	pulseX  float64
	pulseY  float64
	scratch scratch
}

type scene struct{ app *app }

func (s scene) Draw(f *onyx.Frame, area onyx.Rect) { s.app.render(f, area) }

func (a *app) render(f *onyx.Frame, area onyx.Rect) {
	if area.Width <= 0 || area.Height <= 0 {
		return
	}
	a.scratch.prepare(area.Width, area.Height)
	pal := palettes[a.palette]
	r := renderer{
		sc:    &a.scratch,
		buf:   f.Buffer(),
		area:  area,
		bg:    f.Theme().Background,
		pal:   pal,
		t:     a.clock,
		incl:  a.incl,
		cosA:  math.Cos(diskAngle),
		sinA:  math.Sin(diskAngle),
		scale: 2 * float64(area.Height),
	}
	if age := a.clock - a.pulseAt; age >= 0 && age < pulseLife {
		r.pulseX, r.pulseY = a.pulseX, a.pulseY
		r.pulseR = 0.04 + age*0.95
		r.pulseW = 0.032 + age*0.032
		r.pulseAmp = math.Pow(1-age/pulseLife, 1.5)
	}
	r.drawStars()
	r.drawSparks()
	r.drawField()
	a.drawHUD(f, area, pal)
}

func (a *app) drawHUD(f *onyx.Frame, area onyx.Rect, pal palette) {
	w, h := area.Width, area.Height
	if w < 12 || h < 5 {
		return
	}
	buf, bg := f.Buffer(), f.Theme().Background
	muted, bright := vec{0.46, 0.51, 0.63}, vec{0.78, 0.83, 0.92}
	accent := pal.ramp[1]
	style := func(c vec, bold bool) onyx.Style {
		return onyx.Style{FG: c.onyx(), BG: bg, Bold: bold}
	}
	top, bottom := area.Y+1, area.Y+h-2
	if h < 12 {
		top, bottom = area.Y, area.Y+h-1
	}
	left := area.X + 2

	// Title.
	buf.PutString(left, top, "◆ ONYX", style(accent, true))
	titleEnd := left + onyx.TextWidth("◆ ONYX")
	if w >= 64 {
		buf.PutString(titleEnd+2, top, "SINGULARITY", style(muted, false))
		titleEnd += 2 + onyx.TextWidth("SINGULARITY")
	}

	// Status cluster, right aligned.
	status, statusCol := "● LIVE", accent
	if a.paused {
		status, statusCol = "Ⅱ PAUSED", vec{1.0, 0.72, 0.36}
	}
	clock := fmt.Sprintf("%02d:%02d", int(a.clock)/60, int(a.clock)%60)
	const sep = "  ·  "
	rightParts := []struct {
		text string
		st   onyx.Style
	}{
		{pal.name, style(muted, false)},
		{sep, style(vec{0.30, 0.34, 0.44}, false)},
		{clock, style(bright, false)},
		{sep, style(vec{0.30, 0.34, 0.44}, false)},
		{status, style(statusCol, true)},
	}
	total := 0
	for _, p := range rightParts {
		total += onyx.TextWidth(p.text)
	}
	rightEdge := area.X + w - 2
	limit := titleEnd + 2
	for len(rightParts) > 1 && rightEdge-total < limit {
		total -= onyx.TextWidth(rightParts[0].text) + onyx.TextWidth(rightParts[1].text)
		rightParts = rightParts[2:]
	}
	if rightEdge-total >= limit {
		x := rightEdge - total
		for _, p := range rightParts {
			buf.PutString(x, top, p.text, p.st)
			x += onyx.TextWidth(p.text)
		}
	}

	// Controls hint and tilt readout.
	controls := "space pause · ←/→ tilt · p palette · click pulse · q quit"
	switch {
	case w < 46:
		controls = "space · p · q"
	case w < 74:
		controls = "space pause · p palette · q quit"
	}
	controls = onyx.TruncateText(controls, w-4, "…")
	buf.PutString(left, bottom, controls, style(muted, false))

	if w >= 36 {
		tilt := fmt.Sprintf("tilt %d°", int(math.Round(math.Acos(a.incl)*180/math.Pi)))
		tw := onyx.TextWidth(tilt)
		if tx := rightEdge - tw; tx > left+onyx.TextWidth(controls)+2 {
			buf.PutString(tx, bottom, tilt, style(accent, false))
		}
	}
}

func (a *app) Draw(f *onyx.Frame) {
	dt := min(max((f.Time()-a.last).Seconds(), 0), 0.1)
	a.last = f.Time()
	if !a.paused {
		a.clock += dt
	}

	f.Draw(scene{app: a})

	for _, k := range f.Keys() {
		switch k {
		case 'q', onyx.KeyEscape:
			f.Quit()
		case ' ':
			a.paused = !a.paused
			a.last = f.Time()
		case 'p':
			a.palette = (a.palette + 1) % len(palettes)
			if !a.paused {
				a.pulseAt, a.pulseX, a.pulseY = a.clock, 0, 0
			}
		case onyx.KeyLeft:
			a.incl = max(0.28, a.incl-0.04)
		case onyx.KeyRight:
			a.incl = min(0.96, a.incl+0.04)
		}
	}
	if m := f.Mouse(); m.Clicked && !a.paused {
		r := f.Rect()
		if r.Height > 0 {
			a.pulseAt = a.clock
			a.pulseX = (float64(m.X) + 0.5 - float64(r.Width)/2) / float64(r.Height)
			a.pulseY = (float64(r.Height)/2 - float64(m.Y) - 0.5) / float64(r.Height)
			f.ConsumeMouse()
		}
	}
	if !a.paused {
		f.Redraw()
	}
}

func main() {
	theme := onyx.DefaultTheme()
	theme.Background = onyx.RGB(5, 6, 11)
	if err := onyx.Run(
		context.Background(),
		&app{incl: 0.36},
		onyx.WithTheme(theme),
		onyx.WithFPS(fps),
	); err != nil {
		log.Fatal(err)
	}
}
