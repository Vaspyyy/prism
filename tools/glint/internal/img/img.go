// Package img decodes images and draws them in the terminal, either with
// Unicode half blocks (works in any truecolor terminal) or the kitty
// graphics protocol (kitty, WezTerm, Ghostty, lumen).
package img

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/Vaspyyy/prism/tools/glint/internal/regfile"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

var exts = map[string]bool{"png": true, "jpg": true, "jpeg": true, "gif": true, "webp": true, "bmp": true, "tif": true, "tiff": true}

func Supported(ext string) bool { return exts[strings.ToLower(strings.TrimPrefix(ext, "."))] }

const maxDecodeBytes = 64 << 20

func Load(path string) (image.Image, error) {
	f, err := regfile.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > maxDecodeBytes {
		return nil, fmt.Errorf("too large to preview")
	}
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return nil, err
	}
	if cfg.Width*cfg.Height > 50_000_000 {
		return nil, fmt.Errorf("too many pixels to preview")
	}
	f.Seek(0, 0)
	m, _, err := image.Decode(f)
	return m, err
}

func Dimensions(path string) (int, int, error) {
	f, err := regfile.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	return cfg.Width, cfg.Height, err
}

// Fit returns the largest w×h with src's aspect ratio inside maxW×maxH.
func Fit(srcW, srcH, maxW, maxH int) (int, int) {
	if srcW <= 0 || srcH <= 0 {
		return maxW, maxH
	}
	w, h := maxW, srcH*maxW/srcW
	if h > maxH {
		h, w = maxH, srcW*maxH/srcH
	}
	return max(w, 1), max(h, 1)
}

// Resize is a fast box-filter downscale (and nearest-neighbour upscale) with
// direct pixel-buffer fast paths for RGBA, NRGBA, and YCbCr (zero interface
// boxing on the hot path).
func Resize(src image.Image, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 || w <= 0 || h <= 0 {
		return dst
	}

	switch s := src.(type) {
	case *image.RGBA:
		resizeRGBA(dst, s, b.Min.X, b.Min.Y, sw, sh, w, h)
		return dst
	case *image.NRGBA:
		resizeNRGBA(dst, s, b.Min.X, b.Min.Y, sw, sh, w, h)
		return dst
	case *image.YCbCr:
		resizeYCbCr(dst, s, b.Min.X, b.Min.Y, sw, sh, w, h)
		return dst
	}

	for y := range h {
		y0 := b.Min.Y + y*sh/h
		y1 := max(b.Min.Y+(y+1)*sh/h, y0+1)
		sy := max((y1-y0)/4, 1)
		for x := range w {
			x0 := b.Min.X + x*sw/w
			x1 := max(b.Min.X+(x+1)*sw/w, x0+1)
			sx := max((x1-x0)/4, 1)
			var r, g, bl, a, n uint64
			for yy := y0; yy < y1; yy += sy {
				for xx := x0; xx < x1; xx += sx {
					cr, cg, cb, ca := src.At(xx, yy).RGBA()
					r, g, bl, a, n = r+uint64(cr), g+uint64(cg), bl+uint64(cb), a+uint64(ca), n+1
				}
			}
			di := y*dst.Stride + x*4
			dst.Pix[di+0] = uint8(r / n >> 8)
			dst.Pix[di+1] = uint8(g / n >> 8)
			dst.Pix[di+2] = uint8(bl / n >> 8)
			dst.Pix[di+3] = uint8(a / n >> 8)
		}
	}
	return dst
}

func resizeRGBA(dst *image.RGBA, src *image.RGBA, minX, minY, sw, sh, w, h int) {
	sPix, sStride := src.Pix, src.Stride
	dPix, dStride := dst.Pix, dst.Stride
	for y := range h {
		y0 := y * sh / h
		y1 := max((y+1)*sh/h, y0+1)
		sy := max((y1-y0)/4, 1)
		dRow := y * dStride
		for x := range w {
			x0 := x * sw / w
			x1 := max((x+1)*sw/w, x0+1)
			sx := max((x1-x0)/4, 1)
			var r, g, bl, a, n uint32
			for yy := y0; yy < y1; yy += sy {
				sRow := yy * sStride
				for xx := x0; xx < x1; xx += sx {
					si := sRow + xx*4
					r += uint32(sPix[si+0])
					g += uint32(sPix[si+1])
					bl += uint32(sPix[si+2])
					a += uint32(sPix[si+3])
					n++
				}
			}
			di := dRow + x*4
			dPix[di+0] = uint8(r / n)
			dPix[di+1] = uint8(g / n)
			dPix[di+2] = uint8(bl / n)
			dPix[di+3] = uint8(a / n)
		}
	}
	_, _ = minX, minY
}

func resizeNRGBA(dst *image.RGBA, src *image.NRGBA, minX, minY, sw, sh, w, h int) {
	sPix, sStride := src.Pix, src.Stride
	dPix, dStride := dst.Pix, dst.Stride
	for y := range h {
		y0 := y * sh / h
		y1 := max((y+1)*sh/h, y0+1)
		sy := max((y1-y0)/4, 1)
		dRow := y * dStride
		for x := range w {
			x0 := x * sw / w
			x1 := max((x+1)*sw/w, x0+1)
			sx := max((x1-x0)/4, 1)
			var r, g, bl, a, n uint32
			for yy := y0; yy < y1; yy += sy {
				sRow := yy * sStride
				for xx := x0; xx < x1; xx += sx {
					si := sRow + xx*4
					alpha := uint32(sPix[si+3])
					r += uint32(sPix[si+0]) * alpha / 255
					g += uint32(sPix[si+1]) * alpha / 255
					bl += uint32(sPix[si+2]) * alpha / 255
					a += alpha
					n++
				}
			}
			di := dRow + x*4
			dPix[di+0] = uint8(r / n)
			dPix[di+1] = uint8(g / n)
			dPix[di+2] = uint8(bl / n)
			dPix[di+3] = uint8(a / n)
		}
	}
	_, _ = minX, minY
}

func resizeYCbCr(dst *image.RGBA, src *image.YCbCr, minX, minY, sw, sh, w, h int) {
	dPix, dStride := dst.Pix, dst.Stride
	for y := range h {
		y0 := minY + y*sh/h
		y1 := max(minY+(y+1)*sh/h, y0+1)
		sy := max((y1-y0)/4, 1)
		dRow := y * dStride
		for x := range w {
			x0 := minX + x*sw/w
			x1 := max(minX+(x+1)*sw/w, x0+1)
			sx := max((x1-x0)/4, 1)
			var r, g, bl, n uint32
			for yy := y0; yy < y1; yy += sy {
				for xx := x0; xx < x1; xx += sx {
					yi := src.YOffset(xx, yy)
					ci := src.COffset(xx, yy)
					rr, gg, bb := color.YCbCrToRGB(src.Y[yi], src.Cb[ci], src.Cr[ci])
					r += uint32(rr)
					g += uint32(gg)
					bl += uint32(bb)
					n++
				}
			}
			di := dRow + x*4
			dPix[di+0] = uint8(r / n)
			dPix[di+1] = uint8(g / n)
			dPix[di+2] = uint8(bl / n)
			dPix[di+3] = 255
		}
	}
}

// HalfBlocks renders m into at most cols×rows cells using "▀" with a
// foreground (top pixel) and background (bottom pixel) color. Transparent
// pixels show the terminal background. Emits delta SGR to cut PTY bytes.
func HalfBlocks(m image.Image, cols, rows int) []string {
	b := m.Bounds()
	w, h := Fit(b.Dx(), b.Dy(), cols, rows*2)
	h += h % 2
	px := Resize(m, w, h)
	lines := make([]string, 0, h/2)
	buf := make([]byte, 0, w*32)
	for y := 0; y < h; y += 2 {
		buf = buf[:0]
		var prevTop, prevBot color.RGBA
		hasPrev := false
		prevKind := 0 // 0=none, 1=space, 2=top, 3=bot, 4=both
		for x := range w {
			top := px.RGBAAt(x, y)
			bot := px.RGBAAt(x, y+1)
			switch {
			case top.A < 64 && bot.A < 64:
				if prevKind != 1 {
					buf = append(buf, "\x1b[0m"...)
					prevKind = 1
					hasPrev = false
				}
				buf = append(buf, ' ')
			case bot.A < 64:
				if prevKind != 2 || !hasPrev || prevTop != top {
					buf = append(buf, "\x1b[0;38;2;"...)
					buf = appendRGB(buf, top)
					buf = append(buf, 'm')
					prevKind, prevTop, hasPrev = 2, top, true
				}
				buf = append(buf, "▀"...)
			case top.A < 64:
				if prevKind != 3 || !hasPrev || prevBot != bot {
					buf = append(buf, "\x1b[0;38;2;"...)
					buf = appendRGB(buf, bot)
					buf = append(buf, 'm')
					prevKind, prevBot, hasPrev = 3, bot, true
				}
				buf = append(buf, "▄"...)
			default:
				if prevKind != 4 || !hasPrev || prevTop != top || prevBot != bot {
					buf = append(buf, "\x1b[38;2;"...)
					buf = appendRGB(buf, top)
					buf = append(buf, ";48;2;"...)
					buf = appendRGB(buf, bot)
					buf = append(buf, 'm')
					prevKind, prevTop, prevBot, hasPrev = 4, top, bot, true
				}
				buf = append(buf, "▀"...)
			}
		}
		buf = append(buf, "\x1b[0m"...)
		lines = append(lines, string(buf))
	}
	return lines
}

func appendRGB(b []byte, c color.RGBA) []byte {
	b = strconv.AppendInt(b, int64(c.R), 10)
	b = append(b, ';')
	b = strconv.AppendInt(b, int64(c.G), 10)
	b = append(b, ';')
	b = strconv.AppendInt(b, int64(c.B), 10)
	return b
}

// KittySupported guesses whether the terminal speaks the kitty graphics protocol.
func KittySupported() bool {
	switch {
	case os.Getenv("KITTY_WINDOW_ID") != "", os.Getenv("TERM") == "xterm-kitty", os.Getenv("TERM") == "xterm-ghostty":
		return true
	}
	switch os.Getenv("TERM_PROGRAM") {
	case "WezTerm", "ghostty", "lumen":
		return true
	}
	return false
}

// KittyFileSupported reports whether the terminal can read local image files
// directly via Kitty's t=f transmission medium (zero PTY image payload).
func KittyFileSupported() bool {
	return KittySupported() && os.Getenv("SSH_CONNECTION") == "" && os.Getenv("SSH_TTY") == ""
}

// CellsFor picks a cols×rows box for an image so it keeps its aspect ratio.
func CellsFor(m image.Image, maxCols, maxRows int) (int, int) {
	b := m.Bounds()
	return CellsForDims(b.Dx(), b.Dy(), maxCols, maxRows, CellAspect())
}

// CellsForDims picks a cols×rows box for a srcW×srcH image given the terminal's
// cell height/width pixel aspect ratio (typically ~2.0).
func CellsForDims(srcW, srcH, maxCols, maxRows int, cellAspect float64) (int, int) {
	if srcW <= 0 || srcH <= 0 || maxCols <= 0 || maxRows <= 0 {
		return max(maxCols, 1), max(maxRows, 1)
	}
	if cellAspect <= 0 {
		cellAspect = 2.0
	}
	// Effective pixel width = cols, effective pixel height = rows * cellAspect
	maxH := float64(maxRows) * cellAspect
	scale := min(float64(maxCols)/float64(srcW), maxH/float64(srcH))
	c := int(math.Round(float64(srcW) * scale))
	r := int(math.Round(float64(srcH) * scale / cellAspect))
	return max(1, min(c, maxCols)), max(1, min(r, maxRows))
}

// KittyDelete clears all visible kitty graphics placements (for TUI redraws).
const KittyDelete = "\x1b_Ga=d,d=a,q=2\x1b\\"

// KittyFile returns the escape sequence that displays an already-encoded PNG
// file on disk in cols×rows cells without moving the cursor (C=1).
// Locally (Lumen, Kitty, WezTerm, Ghostty) it uses t=f (~120 bytes total,
// ZERO decode/encode in Go). Over SSH it streams the raw PNG bytes directly
// without decoding or re-encoding.
func KittyFile(pngPath string, cols, rows int) string {
	if KittyFileSupported() {
		enc := base64.StdEncoding.EncodeToString([]byte(pngPath))
		return fmt.Sprintf("\x1b_Ga=T,f=100,t=f,q=2,C=1,c=%d,r=%d;%s\x1b\\", cols, rows, enc)
	}
	raw, err := regfile.Read(pngPath, maxDecodeBytes)
	if err != nil {
		return ""
	}
	return kittyPNGBytes(raw, cols, rows)
}

// Kitty returns the escape sequence that draws m at the cursor in cols×rows
// cells without moving the cursor (C=1).
func Kitty(m image.Image, cols, rows int) string {
	// downscale before sending: ~16 px per cell is plenty for a thumbnail
	b := m.Bounds()
	pw, ph := Fit(b.Dx(), b.Dy(), cols*16, rows*32)
	if pw < b.Dx() {
		m = Resize(m, pw, ph)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, m); err != nil {
		return ""
	}
	return kittyPNGBytes(buf.Bytes(), cols, rows)
}

func kittyPNGBytes(pngBytes []byte, cols, rows int) string {
	data := base64.StdEncoding.EncodeToString(pngBytes)
	var sb strings.Builder
	sb.Grow(len(data) + (len(data)/4096+1)*32)
	first := true
	for len(data) > 0 {
		chunk := data[:min(4096, len(data))]
		data = data[len(chunk):]
		more := 0
		if len(data) > 0 {
			more = 1
		}
		if first {
			fmt.Fprintf(&sb, "\x1b_Ga=T,f=100,q=2,C=1,c=%d,r=%d,m=%d;%s\x1b\\", cols, rows, more, chunk)
			first = false
		} else {
			fmt.Fprintf(&sb, "\x1b_Gm=%d;%s\x1b\\", more, chunk)
		}
	}
	return sb.String()
}
