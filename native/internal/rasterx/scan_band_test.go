package rasterx

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"math/rand"
	"testing"

	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

// Keep the former full-canvas vector path as an independent pixel oracle.
type fullScanner struct {
	*ScannerGV
	full vector.Rasterizer
}

func newFullScanner(w, h int, dst draw.Image) *fullScanner {
	s := &fullScanner{ScannerGV: NewScannerGV(w, h, dst, dst.Bounds())}
	s.full.Reset(w, h)
	return s
}
func (s *fullScanner) Start(p fixed.Point26_6) {
	s.set(p)
	s.full.MoveTo(float32(p.X)/64, float32(p.Y)/64)
}
func (s *fullScanner) Line(p fixed.Point26_6) {
	s.set(p)
	s.full.LineTo(float32(p.X)/64, float32(p.Y)/64)
}
func (s *fullScanner) Draw()              { s.full.Draw(s.Dest, s.Dest.Bounds(), s.Source, s.Offset) }
func (s *fullScanner) Clear()             { p := s.full.Size(); s.full.Reset(p.X, p.Y); s.ScannerGV.Clear() }
func (s *fullScanner) SetBounds(w, h int) { s.full.Reset(w, h); s.ScannerGV.SetBounds(w, h) }

func TestScanBandMatchesFullCanvas(t *testing.T) {
	for _, size := range []image.Point{{240, 180}, {640, 480}, {300, 900}, {1320, 798}} {
		for _, origin := range []image.Point{{}, {17, 23}} {
			for _, kind := range []string{"RGBA", "NRGBA", "Alpha"} {
				t.Run(fmt.Sprintf("%dx%d/%v/%s", size.X, size.Y, origin, kind), func(t *testing.T) {
					t.Parallel()
					rect := image.Rectangle{Min: origin, Max: origin.Add(size)}
					makeImage := func() draw.Image {
						switch kind {
						case "NRGBA":
							return image.NewNRGBA(rect)
						case "Alpha":
							return image.NewAlpha(rect)
						default:
							return image.NewRGBA(rect)
						}
					}
					got, want := makeImage(), makeImage()
					a := NewScannerGV(size.X, size.Y, got, rect)
					z := newFullScanner(size.X, size.Y, want)
					random := rand.New(rand.NewSource(42))
					for layer := 0; layer < 50; layer++ {
						a.Clear()
						z.Clear()
						offset := image.Pt(7, -5)
						a.Offset = offset
						z.Offset = offset
						var source interface{} = color.NRGBA{R: 200, G: 50, B: 170, A: 137}
						if layer%2 == 0 {
							source = ColorFunc(func(x, y int) color.Color { return color.NRGBA{R: uint8(x * 3), G: uint8(y * 7), B: 60, A: 170} })
						}
						a.SetColor(source)
						z.SetColor(source)
						clip := image.ZR
						if layer%3 == 0 {
							clip = image.Rect(20, 15, size.X-20, size.Y-15)
						}
						a.SetClip(clip)
						z.SetClip(clip)
						// Include negative coordinates, image crossings, tiny markers, multiple
						// subpaths, and large shapes; all edges are 26.6 device coordinates.
						for contour := 0; contour < 2; contour++ {
							x := random.Intn(size.X+100) - 50
							y := random.Intn(size.Y+100) - 50
							extent := 12
							if layer%5 == 0 {
								extent = size.X
							}
							first := fixed.Point26_6{X: fixed.Int26_6(x*64 + 13), Y: fixed.Int26_6(y*64 + 27)}
							a.Start(first)
							z.Start(first)
							for i := 0; i < 7; i++ {
								p := fixed.Point26_6{X: fixed.Int26_6((x+random.Intn(extent)-extent/2)*64 + random.Intn(64)), Y: fixed.Int26_6((y+random.Intn(extent)-extent/2)*64 + random.Intn(64))}
								a.Line(p)
								z.Line(p)
							}
							a.Line(first)
							z.Line(first)
						}
						a.Draw()
						z.Draw()
						same := false
						switch g := got.(type) {
						case *image.RGBA:
							same = bytes.Equal(g.Pix, want.(*image.RGBA).Pix)
						case *image.NRGBA:
							same = bytes.Equal(g.Pix, want.(*image.NRGBA).Pix)
						case *image.Alpha:
							same = bytes.Equal(g.Pix, want.(*image.Alpha).Pix)
						}
						if !same {
							for y := rect.Min.Y; y < rect.Max.Y; y++ {
								for x := rect.Min.X; x < rect.Max.X; x++ {
									gr, gg, gb, ga := got.At(x, y).RGBA()
									wr, wg, wb, wa := want.At(x, y).RGBA()
									if gr != wr || gg != wg || gb != wb || ga != wa {
										t.Fatalf("layer %d pixel %d,%d: got %v want %v", layer, x, y, got.At(x, y), want.At(x, y))
									}
								}
							}
						}
					}
				})
			}
		}
	}
}

func TestScanBandStrokeMatchesFullCanvas(t *testing.T) {
	for _, w := range []int{300, 512, 513, 799, 800, 801, 802, 803} {
		got, want := image.NewRGBA(image.Rect(0, 0, w, 600)), image.NewRGBA(image.Rect(0, 0, w, 600))
		for _, tc := range []struct {
			dst     *image.RGBA
			scanner Scanner
		}{{got, NewScannerGV(w, 600, got, got.Bounds())}, {want, newFullScanner(w, 600, want)}} {
			d := NewDasher(w, 600, tc.scanner)
			d.SetStroke(fixed.I(7), fixed.I(4), RoundCap, RoundCap, RoundGap, Round, []float64{8, 3}, 0)
			d.SetColor(color.NRGBA{R: 230, G: 50, B: 80, A: 180})
			d.Start(fixed.P(20, 240))
			d.CubeBezier(fixed.P(80, 30), fixed.P(w-30, 470), fixed.P(w-10, 260))
			d.Stop(false)
			d.Draw()
		}
		if !bytes.Equal(got.Pix, want.Pix) {
			t.Fatal("dashed cubic stroke differs", w)
		}
	}
}

// TestScanBandAMD64FloatingSIMDPhase models golang.org/x/image/vector/acc_amd64.s
// floatingAccumulateMaskSIMD (4-lane SSE tree-sum across the flat 2D buffer) so
// non-amd64 hosts (such as arm64 and wasm) also catch mod-4 row/top phase skew.
func TestScanBandAMD64FloatingSIMDPhase(t *testing.T) {
	accumulateSIMD := func(src []float32) []uint32 {
		const almost65536 = float32(0x1.fffffcp+15)
		dst := make([]uint32, len(src))
		var x7 float32
		n4 := len(src) &^ 3
		for i := 0; i < n4; i += 4 {
			a, b, c, d := src[i+0], src[i+1], src[i+2], src[i+3]
			ab := float32(a + b)
			cd := float32(c + d)
			abc := float32(ab + c)
			abcd := float32(ab + cd)
			lanes := [4]float32{
				float32(x7 + a),
				float32(x7 + ab),
				float32(x7 + abc),
				float32(x7 + abcd),
			}
			x7 = lanes[3]
			for k := 0; k < 4; k++ {
				v := float32(math.Abs(float64(lanes[k])))
				if v > 1 {
					v = 1
				}
				dst[i+k] = uint32(float32(v * almost65536))
			}
		}
		for i := n4; i < len(src); i++ {
			x7 = float32(x7 + src[i])
			v := float32(math.Abs(float64(x7)))
			if v > 1 {
				v = 1
			}
			dst[i] = uint32(float32(v * almost65536))
		}
		return dst
	}

	lineTo := func(bufF32 []float32, sizeX, sizeY int, ax, ay, bx, by float32) {
		dir := float32(1)
		if ay > by {
			dir, ax, ay, bx, by = -1, bx, by, ax, ay
		}
		if by-ay <= 0.000001 {
			return
		}
		dxdy := (bx - ax) / (by - ay)
		x := ax
		y := int32(math.Floor(float64(ay)))
		yMax := int32(math.Ceil(float64(by)))
		if yMax > int32(sizeY) {
			yMax = int32(sizeY)
		}
		width := int32(sizeX)
		clamp := func(i, w int32) uint {
			if i < 0 {
				return 0
			}
			if i < w {
				return uint(i)
			}
			return uint(w)
		}
		for ; y < yMax; y++ {
			dy := min(float32(y+1), by) - max(float32(y), ay)
			xNext := x + float32(dy*dxdy)
			if y < 0 {
				x = xNext
				continue
			}
			buf := bufF32[y*width:]
			d := float32(dy * dir)
			x0, x1 := x, xNext
			if x > xNext {
				x0, x1 = x1, x0
			}
			x0i := int32(math.Floor(float64(x0)))
			x0Floor := float32(x0i)
			x1i := int32(math.Ceil(float64(x1)))
			x1Ceil := float32(x1i)
			if x1i <= x0i+1 {
				xmf := float32(0.5*(x+xNext)) - x0Floor
				if i := clamp(x0i+0, width); i < uint(len(buf)) {
					buf[i] += d - float32(d*xmf)
				}
				if i := clamp(x0i+1, width); i < uint(len(buf)) {
					buf[i] += float32(d * xmf)
				}
			} else {
				s := 1 / (x1 - x0)
				x0f := x0 - x0Floor
				oneMinusX0f := 1 - x0f
				a0 := float32(0.5 * s * oneMinusX0f * oneMinusX0f)
				x1f := x1 - x1Ceil + 1
				am := float32(0.5 * s * x1f * x1f)
				if i := clamp(x0i, width); i < uint(len(buf)) {
					buf[i] += float32(d * a0)
				}
				if x1i == x0i+2 {
					if i := clamp(x0i+1, width); i < uint(len(buf)) {
						buf[i] += float32(d * (1 - a0 - am))
					}
				} else {
					a1 := float32(s * (1.5 - x0f))
					if i := clamp(x0i+1, width); i < uint(len(buf)) {
						buf[i] += float32(d * (a1 - a0))
					}
					dTimesS := float32(d * s)
					for xi := x0i + 2; xi < x1i-1; xi++ {
						if i := clamp(xi, width); i < uint(len(buf)) {
							buf[i] += dTimesS
						}
					}
					a2 := a1 + float32(s*float32(x1i-x0i-3))
					if i := clamp(x1i-1, width); i < uint(len(buf)) {
						buf[i] += float32(d * (1 - a2 - am))
					}
				}
				if i := clamp(x1i, width); i < uint(len(buf)) {
					buf[i] += float32(d * am)
				}
			}
			x = xNext
		}
	}

	const h = 600
	for _, w := range []int{513, 799, 800, 801, 802, 803} {
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		sc := NewScannerGV(w, h, dst, dst.Bounds())
		d := NewDasher(w, h, sc)
		d.SetStroke(fixed.I(7), fixed.I(4), RoundCap, RoundCap, RoundGap, Round, []float64{8, 3}, 0)
		d.SetColor(color.NRGBA{R: 230, G: 50, B: 80, A: 180})
		d.Start(fixed.P(20, 240))
		d.CubeBezier(fixed.P(80, 30), fixed.P(w-30, 470), fixed.P(w-10, 260))
		d.Stop(false)

		top := max(0, int(sc.minY>>6)-1) &^ 3
		bottom := min(h, int((int64(sc.maxY)+63)>>6)+1)
		bandWidth := min(w, int((int64(sc.maxX)+63)>>6)+1)
		rasterWidth := bandWidth
		if w > 512 && rasterWidth <= 512 {
			rasterWidth = 513
		}
		rasterWidth += (w - rasterWidth) & 3
		rasterHeight := bottom - top

		fullF32 := make([]float32, w*h)
		bandF32 := make([]float32, rasterWidth*rasterHeight)
		var fx, fy, bx, by float32
		for _, e := range sc.edges {
			nfx, nfy := float32(e.point.X)/64, float32(e.point.Y)/64
			nbx, nby := nfx, float32(int64(e.point.Y)-int64(top)*64)/64
			if !e.start {
				lineTo(fullF32, w, h, fx, fy, nfx, nfy)
				lineTo(bandF32, rasterWidth, rasterHeight, bx, by, nbx, nby)
			}
			fx, fy, bx, by = nfx, nfy, nbx, nby
		}

		fullMask := accumulateSIMD(fullF32)
		bandMask := accumulateSIMD(bandF32)
		for y := 0; y < rasterHeight; y++ {
			for x := 0; x < bandWidth; x++ {
				if bandMask[y*rasterWidth+x] != fullMask[(top+y)*w+x] {
					t.Fatalf("w=%d row=%d col=%d: band mask %d != full mask %d",
						w, top+y, x, bandMask[y*rasterWidth+x], fullMask[(top+y)*w+x])
				}
			}
		}
	}
}

func TestScanBandBoundaryAndReuse(t *testing.T) {
	for _, size := range []image.Point{{512, 512}, {513, 512}, {512, 513}, {127, 1024}} {
		got, want := image.NewRGBA(image.Rect(0, 0, size.X, size.Y)), image.NewRGBA(image.Rect(0, 0, size.X, size.Y))
		a, z := NewScannerGV(size.X, size.Y, got, got.Bounds()), newFullScanner(size.X, size.Y, want)
		for _, points := range [][]fixed.Point26_6{
			{fixed.P(10, -40), fixed.P(50, -20), fixed.P(80, -10)},
			{fixed.P(10, size.Y+20), fixed.P(50, size.Y+30), fixed.P(80, size.Y+60)},
			{fixed.P(-100, 250), fixed.P(size.X+100, 251), fixed.P(size.X+100, 260), fixed.P(-100, 260)},
			{{X: 641, Y: fixed.Int26_6((size.Y-1)*64 + 1)}, {X: 3203, Y: fixed.Int26_6(size.Y*64 + 33)}, {X: 6000, Y: fixed.Int26_6((size.Y-1)*64 + 61)}},
			{fixed.P(50, 100), fixed.P(100, 200000), fixed.P(200, 150)},
			{fixed.P(50, 100), {X: 6400, Y: 1 << 30}, fixed.P(200, 150)},
		} {
			for _, scanner := range []Scanner{a, z} {
				scanner.Clear()
				scanner.SetColor(color.NRGBA{R: 20, G: 100, B: 200, A: 130})
				scanner.Start(points[0])
				for _, p := range points[1:] {
					scanner.Line(p)
				}
				scanner.Line(points[0])
				scanner.Draw()
			}
			if !bytes.Equal(got.Pix, want.Pix) {
				t.Fatalf("boundary mismatch size=%v points=%v", size, points)
			}
		}
		// Clear prevents a previous path from leaking into a subsequent empty draw.
		before := append([]byte(nil), got.Pix...)
		a.Clear()
		a.Draw()
		if !bytes.Equal(before, got.Pix) {
			t.Fatal("empty draw changed image")
		}
		a.SetBounds(32, 32)
		z.SetBounds(32, 32)
		got = image.NewRGBA(image.Rect(0, 0, 32, 32))
		want = image.NewRGBA(image.Rect(0, 0, 32, 32))
		a.Dest = got
		z.Dest = want
		for _, scanner := range []Scanner{a, z} {
			scanner.SetColor(color.Black)
			scanner.Start(fixed.P(2, 2))
			scanner.Line(fixed.P(20, 3))
			scanner.Line(fixed.P(16, 25))
			scanner.Line(fixed.P(2, 2))
			scanner.Draw()
		}
		if !bytes.Equal(got.Pix, want.Pix) {
			t.Fatal("resize mismatch")
		}
	}
}

func BenchmarkScannerSmallPath(b *testing.B) {
	for _, full := range []bool{false, true} {
		name := "band"
		if full {
			name = "full-canvas"
		}
		b.Run(name, func(b *testing.B) {
			dst := image.NewRGBA(image.Rect(0, 0, 1320, 798))
			var s Scanner = NewScannerGV(1320, 798, dst, dst.Bounds())
			if full {
				s = newFullScanner(1320, 798, dst)
			}
			s.SetColor(color.RGBA{R: 100, G: 180, B: 30, A: 255})
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				s.Clear()
				s.Start(fixed.P(100, 200))
				s.Line(fixed.P(106, 200))
				s.Line(fixed.P(106, 206))
				s.Line(fixed.P(100, 206))
				s.Line(fixed.P(100, 200))
				s.Draw()
			}
		})
	}
}

// Open contours can leave coverage extending beyond their geometric bounds.
func TestScanBandOpenContours(t *testing.T) {
	for _, w := range []int{240, 1320} {
		got, want := image.NewRGBA(image.Rect(0, 0, w, 180)), image.NewRGBA(image.Rect(0, 0, w, 180))
		a, z := NewScannerGV(w, 180, got, got.Bounds()), newFullScanner(w, 180, want)
		for _, scanner := range []Scanner{a, z} {
			scanner.SetColor(color.NRGBA{R: 200, G: 80, B: 20, A: 130})
			scanner.Start(fixed.P(20, 20))
			scanner.Line(fixed.P(60, 90))
			scanner.Start(fixed.P(80, 30))
			scanner.Line(fixed.P(90, 60))
			scanner.Line(fixed.P(80, 30))
			scanner.Draw()
		}
		// The existing scanner limits work to the vertical path band. Within
		// that band, an open contour must retain coverage to the right edge.
		for y := 19; y < 91; y++ {
			start, end := got.PixOffset(0, y), got.PixOffset(w-1, y)+4
			if !bytes.Equal(got.Pix[start:end], want.Pix[start:end]) {
				t.Fatalf("open contour mismatch at width %d row %d", w, y)
			}
		}
	}
}

func TestClosedContourPieces(t *testing.T) {
	a, b, c := fixed.P(10, 20), fixed.P(60, 30), fixed.P(40, 80)
	edge := func(p fixed.Point26_6) scanEdge { return scanEdge{point: p} }
	start := func(p fixed.Point26_6) scanEdge { return scanEdge{point: p, start: true} }
	for _, tc := range []struct {
		name   string
		edges  []scanEdge
		closed bool
	}{
		{"empty", nil, false},
		{"closed", []scanEdge{start(a), edge(b), edge(c), edge(a)}, true},
		{"split", []scanEdge{start(a), edge(b), start(c), edge(a), start(b), edge(c)}, true},
		{"reversed piece", []scanEdge{start(a), edge(b), start(a), edge(c), start(b), edge(c)}, false},
		{"open", []scanEdge{start(a), edge(b), start(b), edge(c)}, false},
		{"one unit gap", []scanEdge{start(a), edge(b), start(b), edge(fixed.Point26_6{X: a.X + 1, Y: a.Y})}, false},
		{"multiple loops", []scanEdge{start(a), edge(b), start(b), edge(a), start(c), edge(c)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := closedContourPieces(tc.edges); got != tc.closed {
				t.Fatalf("closed=%v want %v", got, tc.closed)
			}
		})
	}
	// The bound limits work even for many disjoint, unfinished pieces.
	var many []scanEdge
	for i := 0; i < 20; i++ {
		many = append(many, start(fixed.P(i*2, 0)), edge(fixed.P(i*2+1, 0)))
	}
	if closedContourPieces(many) {
		t.Fatal("unmatched endpoints accepted")
	}
	// Even a closed collection can exceed the scratch bound; decline safely.
	for i := 0; i < 20; i++ {
		many = append(many, start(fixed.P(i*2+1, 0)), edge(fixed.P(i*2, 0)))
	}
	if closedContourPieces(many) {
		t.Fatal("scratch limit must conservatively decline optimization")
	}

}

func TestScanSplitContoursMatchesFullCanvas(t *testing.T) {
	for _, w := range []int{240, 513, 1320} {
		for _, origin := range []image.Point{{}, {17, 23}} {
			bounds := image.Rectangle{Min: origin, Max: origin.Add(image.Pt(w, 180))}
			got, want := image.NewRGBA(bounds), image.NewRGBA(bounds)
			for _, scanner := range []Scanner{NewScannerGV(w, 180, got, bounds), newFullScanner(w, 180, want)} {
				scanner.SetColor(color.NRGBA{R: 180, G: 90, B: 30, A: 130})
				a, b, c := fixed.Point26_6{X: 651, Y: 1291}, fixed.Point26_6{X: 3839, Y: 1937}, fixed.Point26_6{X: 2573, Y: 5101}
				// Unordered directed pieces still form the same closed triangle.
				scanner.Start(a)
				scanner.Line(b)
				scanner.Start(c)
				scanner.Line(a)
				scanner.Start(b)
				scanner.Line(c)
				scanner.Draw()
			}
			if !bytes.Equal(got.Pix, want.Pix) {
				t.Fatalf("split contours differ at width %d origin %v", w, origin)
			}
		}
	}
}
