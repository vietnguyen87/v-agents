// Package snapshot renders a picture of the mobile Work tab from live daemon data.
// It is used by `hostd --screenshot` so a build can be checked without a browser.
package snapshot

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"strings"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// Scale renders at 2x for a crisp phone-sized picture (430x932 logical points).
const (
	Scale  = 2
	Width  = 430
	Height = 932
)

// Palette mirrors the web client's CSS variables.
var (
	cBg      = rgb(0x0f1420)
	cSurface = rgb(0x182031)
	cSurf2   = rgb(0x212b40)
	cBorder  = rgb(0x2a3550)
	cText    = rgb(0xe6ebf5)
	cMuted   = rgb(0x8b97b0)
	cAccent  = rgb(0x5b8cff)
	cGreen   = rgb(0x34c77b)
	cAmber   = rgb(0xf0b429)
	cRed     = rgb(0xef5b5b)
	cPurple  = rgb(0xa57cff)
	cOrange  = rgb(0xff9a5b)
)

func rgb(v uint32) color.RGBA { return color.RGBA{uint8(v >> 16), uint8(v >> 8), uint8(v), 255} }

// TaskRow is one task card.
type TaskRow struct {
	Title, Status, Meta1, Meta2 string
}

// NoteRow is one inbox entry.
type NoteRow struct {
	Message, Meta, Severity string
}

// Data is everything drawn.
type Data struct {
	Profile        string
	Connected      bool
	CPU, Mem, Disk float64
	Running, Max   int
	Sessions       int
	Tasks          []TaskRow
	Notes          []NoteRow
	Unread         int
	Footer         string
}

type canvas struct {
	img                         *image.RGBA
	regular, bold, small, title font.Face
}

func face(ttf []byte, size float64) font.Face {
	f, err := opentype.Parse(ttf)
	if err != nil {
		panic(err)
	}
	fc, err := opentype.NewFace(f, &opentype.FaceOptions{Size: size * Scale, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		panic(err)
	}
	return fc
}

// Render draws the Work tab.
func Render(d Data) *image.RGBA {
	c := &canvas{
		img:     image.NewRGBA(image.Rect(0, 0, Width*Scale, Height*Scale)),
		regular: face(goregular.TTF, 13), bold: face(gobold.TTF, 14.5), small: face(goregular.TTF, 11.5), title: face(gobold.TTF, 18),
	}
	draw.Draw(c.img, c.img.Bounds(), &image.Uniform{cBg}, image.Point{}, draw.Src)

	// Top bar.
	c.rect(0, 0, Width, 56, 0, rgb(0x111726))
	c.rect(0, 56, Width, 1, 0, cBorder)
	c.gradientSquare(14, 17, 22)
	c.text(46, 35, "Work", c.title, cText)
	chipW := 150
	c.rect(Width-14-chipW, 13, chipW, 30, 15, cSurface)
	dot := cRed
	if d.Connected {
		dot = cGreen
	}
	c.circle(Width-14-chipW+16, 28, 4, dot)
	c.text(Width-14-chipW+28, 33, c.fit(d.Profile, c.regular, chipW-38), c.regular, cText)

	y := 68
	// Host strip.
	c.rect(12, y, Width-24, 70, 14, cSurface)
	c.text(26, y+22, "Host", c.bold, cText)
	c.text(Width-26-c.measure(statusLine(d), c.small), y+22, statusLine(d), c.small, cMuted)
	gx := 26
	gw := (Width - 52 - 20) / 3
	for i, g := range []struct {
		name string
		v    float64
	}{{"CPU", d.CPU}, {"MEM", d.Mem}, {"DISK", d.Disk}} {
		x := gx + i*(gw+10)
		c.text(x, y+44, g.name+" "+pct(g.v), c.small, cMuted)
		c.rect(x, y+52, gw, 7, 3, cSurf2)
		fill := cAccent
		if g.v >= 90 {
			fill = cRed
		} else if g.v >= 72 {
			fill = cAmber
		}
		c.rect(x, y+52, max(4, int(float64(gw)*g.v/100)), 7, 3, fill)
	}
	y += 82

	// Toolbar: segmented filter + new task button.
	c.rect(12, y, 196, 32, 10, cSurface)
	c.rect(80, y+3, 40, 26, 8, cSurf2)
	c.text(26, y+21, "Active", c.regular, cMuted)
	c.text(90, y+21, "All", c.regular, cText)
	c.text(128, y+21, "Archived", c.regular, cMuted)
	c.rect(Width-12-78, y, 78, 32, 10, cAccent)
	c.text(Width-12-66, y+21, "+ Task", c.bold, color.RGBA{255, 255, 255, 255})
	y += 44

	if len(d.Tasks) == 0 {
		c.rect(12, y, Width-24, 70, 14, cSurface)
		c.text(26, y+40, "No active tasks. Create one with “+ Task”.", c.regular, cMuted)
		y += 82
	}
	for _, t := range d.Tasks {
		if y > Height-64-200 {
			break
		}
		c.rect(12, y, Width-24, 82, 14, cBorder)
		c.rect(13, y+1, Width-26, 80, 13, cSurface)
		label := strings.ReplaceAll(t.Status, "_", " ")
		lw := c.measure(label, c.small) + 16
		bg, fg := statusColors(t.Status)
		c.rect(Width-26-lw, y+12, lw, 20, 10, bg)
		c.text(Width-26-lw+8, y+26, label, c.small, fg)
		c.text(26, y+27, c.fit(t.Title, c.bold, Width-26-lw-40), c.bold, cText)
		c.text(26, y+49, c.fit(t.Meta1, c.small, Width-52), c.small, cMuted)
		c.text(26, y+68, c.fit(t.Meta2, c.small, Width-52), c.small, cMuted)
		y += 92
	}

	// Inbox preview.
	if len(d.Notes) > 0 && y < Height-64-90 {
		y += 4
		c.text(16, y+14, "Inbox", c.bold, cText)
		c.text(66, y+14, itoa(d.Unread)+" unread", c.small, cMuted)
		y += 24
		for _, n := range d.Notes {
			if y > Height-64-70 {
				break
			}
			c.rect(12, y, Width-24, 56, 12, cSurface)
			sev := cAccent
			switch n.Severity {
			case "warning":
				sev = cAmber
			case "critical":
				sev = cRed
			}
			c.rect(20, y+10, 4, 36, 2, sev)
			c.text(34, y+24, c.fit(n.Message, c.regular, Width-70), c.regular, cText)
			c.text(34, y+43, c.fit(n.Meta, c.small, Width-70), c.small, cMuted)
			y += 64
		}
	}
	if d.Footer != "" {
		c.text(16, Height-64-12, c.fit(d.Footer, c.small, Width-32), c.small, cMuted)
	}

	// Tab bar.
	c.rect(0, Height-64, Width, 64, 0, rgb(0x111726))
	c.rect(0, Height-64, Width, 1, 0, cBorder)
	tabs := []string{"Work", "Terminal", "Resources", "Chat", "Inbox"}
	tw := Width / len(tabs)
	for i, name := range tabs {
		col := cMuted
		if i == 0 {
			col = cAccent
		}
		cx := i*tw + tw/2
		c.outline(cx-11, Height-52, 22, 22, []int{6, 4, 11, 10, 6}[i], col)
		c.text(cx-c.measure(name, c.small)/2, Height-14, name, c.small, col)
		if name == "Inbox" && d.Unread > 0 {
			b := itoa(d.Unread)
			bw := max(18, c.measure(b, c.small)+10)
			c.rect(cx+4, Height-58, bw, 18, 9, cRed)
			c.text(cx+4+(bw-c.measure(b, c.small))/2, Height-45, b, c.small, color.RGBA{255, 255, 255, 255})
		}
	}
	return c.img
}

func statusLine(d Data) string {
	return itoa(d.Running) + "/" + itoa(d.Max) + " running · " + itoa(d.Sessions) + " live sessions"
}

func statusColors(s string) (color.RGBA, color.RGBA) {
	switch s {
	case "RUNNING":
		return rgb(0x173a2a), cGreen
	case "WAITING_FOR_INPUT":
		return rgb(0x3d3317), cAmber
	case "WAITING_FOR_APPROVAL":
		return rgb(0x45251a), cOrange
	case "COMPLETED":
		return rgb(0x1b2f4d), cAccent
	case "FAILED":
		return rgb(0x45191c), cRed
	case "QUEUED":
		return rgb(0x33304d), cPurple
	}
	return cBorder, cMuted
}

// Save writes the picture as PNG.
func Save(img image.Image, path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, img)
}

// ---- drawing primitives (logical points, scaled) ----

func (c *canvas) rect(x, y, w, h, r int, col color.RGBA) {
	x, y, w, h, r = x*Scale, y*Scale, w*Scale, h*Scale, r*Scale
	for py := y; py < y+h; py++ {
		for px := x; px < x+w; px++ {
			if r > 0 && !insideRounded(px-x, py-y, w, h, r) {
				continue
			}
			c.img.SetRGBA(px, py, col)
		}
	}
}

func insideRounded(px, py, w, h, r int) bool {
	cx, cy := -1, -1
	switch {
	case px < r && py < r:
		cx, cy = r, r
	case px >= w-r && py < r:
		cx, cy = w-r-1, r
	case px < r && py >= h-r:
		cx, cy = r, h-r-1
	case px >= w-r && py >= h-r:
		cx, cy = w-r-1, h-r-1
	default:
		return true
	}
	dx, dy := px-cx, py-cy
	return dx*dx+dy*dy <= r*r
}

func (c *canvas) outline(x, y, w, h, r int, col color.RGBA) {
	c.rect(x, y, w, h, r, col)
	c.rect(x+2, y+2, w-4, h-4, max(r-2, 0), rgb(0x111726))
}

func (c *canvas) circle(cx, cy, r int, col color.RGBA) { c.rect(cx-r, cy-r, 2*r, 2*r, r, col) }

func (c *canvas) gradientSquare(x, y, s int) {
	for i := 0; i < s*Scale; i++ {
		t := float64(i) / float64(s*Scale)
		col := color.RGBA{lerp(cAccent.R, cPurple.R, t), lerp(cAccent.G, cPurple.G, t), lerp(cAccent.B, cPurple.B, t), 255}
		for j := 0; j < s*Scale; j++ {
			if insideRounded(i, j, s*Scale, s*Scale, 7*Scale) {
				c.img.SetRGBA(x*Scale+i, y*Scale+j, col)
			}
		}
	}
}

func lerp(a, b uint8, t float64) uint8 { return uint8(float64(a) + (float64(b)-float64(a))*t) }

func (c *canvas) text(x, baseline int, s string, f font.Face, col color.RGBA) {
	d := &font.Drawer{Dst: c.img, Src: &image.Uniform{col}, Face: f, Dot: fixed.P(x*Scale, baseline*Scale)}
	d.DrawString(s)
}

func (c *canvas) measure(s string, f font.Face) int {
	return font.MeasureString(f, s).Round() / Scale
}

// fit truncates s with an ellipsis to at most w points.
func (c *canvas) fit(s string, f font.Face, w int) string {
	if c.measure(s, f) <= w {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && c.measure(string(r)+"…", f) > w {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}

func pct(v float64) string { return itoa(int(v+0.5)) + "%" }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}
