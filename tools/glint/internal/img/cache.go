package img

import (
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"image"
	"image/png"
	"net/url"
	"os"
	"path/filepath"

	"github.com/Vaspyyy/prism/tools/glint/internal/regfile"
)

func cacheHome() string {
	if d := os.Getenv("XDG_CACHE_HOME"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache")
}

// freedesktop thumbnail buckets and their max edge length in pixels.
var buckets = []struct {
	dir  string
	size int
}{{"normal", 128}, {"large", 256}, {"x-large", 512}, {"xx-large", 1024}}

func decodePNG(path string) (image.Image, error) {
	f, err := regfile.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return png.Decode(f)
}

var pngSig = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

// pngDimensions reads ONLY the first 24 bytes of a PNG file (signature + IHDR)
// to get width and height without decompressing any pixel data.
func pngDimensions(path string) (w, h int, ok bool) {
	var hdr [24]byte
	data, err := regfile.ReadInto(path, hdr[:0], 24)
	if err != nil || len(data) < 24 {
		return 0, 0, false
	}
	if !bytes.Equal(data[:8], pngSig) || string(data[12:16]) != "IHDR" {
		return 0, 0, false
	}
	w = int(binary.BigEndian.Uint32(data[16:20]))
	h = int(binary.BigEndian.Uint32(data[20:24]))
	return w, h, w > 0 && h > 0
}

// ThumbFile ensures a downscaled PNG thumbnail exists on disk and returns its
// path and dimensions. On a cache hit (freedesktop or glint cache), it reads
// ONLY the 24-byte PNG header — ZERO PNG decode and ZERO PNG re-encode!
func ThumbFile(path string, minPx int) (pngPath string, w, h int, err error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", 0, 0, err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", 0, 0, err
	}
	cache := cacheHome()

	uri := (&url.URL{Scheme: "file", Path: abs}).String()
	sum := md5.Sum([]byte(uri))
	name := hex.EncodeToString(sum[:]) + ".png"
	for _, b := range buckets {
		if b.size < minPx {
			continue
		}
		p := filepath.Join(cache, "thumbnails", b.dir, name)
		if ts, serr := os.Stat(p); serr == nil && !ts.ModTime().Before(st.ModTime()) {
			if tw, th, ok := pngDimensions(p); ok {
				return p, tw, th, nil
			}
		}
	}

	size := 256
	if minPx > 256 {
		size = 512
	}
	key := sha1.Sum([]byte(fmt.Sprintf("%s|%d|%d|%d", abs, st.Size(), st.ModTime().UnixNano(), size)))
	own := filepath.Join(cache, "glint", "thumbs", hex.EncodeToString(key[:])+".png")
	if tw, th, ok := pngDimensions(own); ok {
		return own, tw, th, nil
	}

	// If the source itself is already a small PNG (<= size on both sides),
	// pass it straight through without decoding or caching a duplicate!
	if tw, th, ok := pngDimensions(abs); ok && tw <= size && th <= size {
		return abs, tw, th, nil
	}

	m, err := Load(abs)
	if err != nil {
		return "", 0, 0, err
	}
	b := m.Bounds()
	tw, th := b.Dx(), b.Dy()
	if tw > size || th > size {
		tw, th = Fit(tw, th, size, size)
		m = Resize(m, tw, th)
	}
	if err := os.MkdirAll(filepath.Dir(own), 0o755); err == nil {
		if f, err := os.CreateTemp(filepath.Dir(own), ".thumb-*"); err == nil {
			enc := png.Encoder{CompressionLevel: png.BestSpeed}
			if enc.Encode(f, m) == nil && f.Close() == nil {
				if os.Rename(f.Name(), own) == nil {
					return own, tw, th, nil
				}
			} else {
				f.Close()
				os.Remove(f.Name())
			}
		}
	}
	return "", tw, th, fmt.Errorf("failed to write thumbnail cache")
}

// Thumb returns a downscaled version of the image at path whose longest edge
// is at least minPx (when the source is that large). It reuses thumbnails
// file managers already generated (~/.cache/thumbnails), then glint's own
// cache, and only decodes the original as a last resort, caching the result.
func Thumb(path string, minPx int) (image.Image, error) {
	if pngPath, _, _, err := ThumbFile(path, minPx); err == nil && pngPath != "" {
		if m, err := decodePNG(pngPath); err == nil {
			return m, nil
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	m, err := Load(abs)
	if err != nil {
		return nil, err
	}
	size := 256
	if minPx > 256 {
		size = 512
	}
	b := m.Bounds()
	if b.Dx() > size || b.Dy() > size {
		w, h := Fit(b.Dx(), b.Dy(), size, size)
		m = Resize(m, w, h)
	}
	return m, nil
}
