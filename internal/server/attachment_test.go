package server_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestReadAttachment(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		data     []byte
		wantText []string
		wantMIME string // "" means no image in the result
		wantW    int    // size of the returned image, when checked
		wantH    int
		same     bool // the image is returned byte for byte
		check    func(t *testing.T, img image.Image)
	}{
		{name: "a small PNG is returned as it is",
			file: "Files/small.png", data: pngImage(t, 40, 20, false),
			wantText: []string{"Files/small.png · image/png · ", " · 40×20\n"}, wantMIME: "image/png", same: true},
		{name: "the content decides the type when the extension lies",
			file: "Files/photo.jpg", data: pngImage(t, 10, 10, false),
			wantText: []string{"Files/photo.jpg · image/png"}, wantMIME: "image/png", same: true},
		{name: "a wide image is scaled to 1568 px on the long side as JPEG",
			file: "Files/wide.png", data: pngImage(t, 2000, 1000, false),
			wantText: []string{"2000×1000", "Returned as 1568×784 JPEG"}, wantMIME: "image/jpeg", wantW: 1568, wantH: 784},
		{name: "a large noisy image is shrunk until it fits the size limit",
			file: "Files/noise.png", data: pngImage(t, 1200, 1200, true),
			wantText: []string{"MB · 1200×1200", "Returned as"}, wantMIME: "image/jpeg"},
		{name: "a JPEG rotated by EXIF is turned upright",
			file: "Files/rotated.jpg", data: jpegWithOrientation(t, 60, 30, 6),
			wantText: []string{"image/jpeg", "60×30", "Returned as 30×60 JPEG"}, wantMIME: "image/jpeg", wantW: 30, wantH: 60,
			// The source is black on the left and white on the right; EXIF 6
			// means "rotate 90° clockwise to display", so the top turns black.
			check: func(t *testing.T, img image.Image) {
				top, _, _, _ := img.At(15, 5).RGBA()
				bottom, _, _, _ := img.At(15, 55).RGBA()
				if top > 0x4000 || bottom < 0xc000 {
					t.Errorf("not rotated clockwise: top %x, bottom %x", top, bottom)
				}
			}},
		{name: "a small WebP is returned as it is",
			file: "Files/small.webp", data: testdata(t, "small.webp"),
			wantText: []string{"Files/small.webp · image/webp", "20×10"}, wantMIME: "image/webp", same: true},
		{name: "a large WebP is scaled down to JPEG",
			file: "Files/large.webp", data: testdata(t, "large.webp"),
			wantText: []string{"2400×1200", "Returned as 1568×784 JPEG"}, wantMIME: "image/jpeg", wantW: 1568, wantH: 784},
		{name: "a small JPEG without EXIF is returned as it is",
			file: "Files/plain.jpg", data: jpegWithOrientation(t, 40, 20, 0),
			wantText: []string{"image/jpeg", "40×20\n"}, wantMIME: "image/jpeg", same: true},
		{name: "a small JPEG with EXIF is re-encoded, dropping EXIF",
			file: "Files/upright.jpg", data: jpegWithOrientation(t, 40, 20, 1),
			wantText: []string{"Returned as 40×20 JPEG"}, wantMIME: "image/jpeg", wantW: 40, wantH: 20},
		{name: "a broken image returns only a description",
			file: "Files/broken.png", data: []byte("\x89PNG\r\n\x1a\n\x00\x01"),
			wantText: []string{"image/png", "Cannot be decoded"}},
		{name: "a PDF returns its type and size only",
			file: "Files/doc.pdf", data: []byte("%PDF-1.7\n\xe2\xe3\xcf\xd3\n1 0 obj\n"),
			wantText: []string{"Files/doc.pdf · application/pdf · 22 B", "only its type and size"}},
		{name: "an unknown binary is application/octet-stream",
			file: "Files/blob.bin", data: []byte{0, 1, 2, 0xff, 0xfe},
			wantText: []string{"Files/blob.bin · application/octet-stream · 5 B"}},
	}
	cs, dir := connectVault(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, c.file), c.data, 0o644); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "read", Arguments: map[string]any{"path": c.file}})
			if err != nil || res.IsError {
				t.Fatalf("read %s: %v %+v", c.file, err, res)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			for _, w := range c.wantText {
				if !strings.Contains(text, w) {
					t.Errorf("text lacks %q:\n%s", w, text)
				}
			}
			if c.wantMIME == "" {
				if len(res.Content) != 1 {
					t.Errorf("want text only, got %d items", len(res.Content))
				}
				return
			}
			if len(res.Content) != 2 {
				t.Fatalf("want text and image, got %d items", len(res.Content))
			}
			img := res.Content[1].(*mcp.ImageContent)
			if img.MIMEType != c.wantMIME {
				t.Errorf("MIME %s, want %s", img.MIMEType, c.wantMIME)
			}
			if len(img.Data) > 700<<10 {
				t.Errorf("image is %d bytes, over the limit", len(img.Data))
			}
			if c.same && !bytes.Equal(img.Data, c.data) {
				t.Errorf("image was changed")
			}
			if c.wantW > 0 {
				cfg, _, err := image.DecodeConfig(bytes.NewReader(img.Data))
				if err != nil || cfg.Width != c.wantW || cfg.Height != c.wantH {
					t.Errorf("image is %d×%d (%v), want %d×%d", cfg.Width, cfg.Height, err, c.wantW, c.wantH)
				}
			}
			if c.check != nil {
				decoded, _, err := image.Decode(bytes.NewReader(img.Data))
				if err != nil {
					t.Fatal(err)
				}
				c.check(t, decoded)
			}
		})
	}
}

func testdata(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func pngImage(t *testing.T, w, h int, noise bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewPCG(1, 2))
	for i := range img.Pix {
		if noise {
			img.Pix[i] = uint8(r.Uint32())
		} else {
			img.Pix[i] = 0x80
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// jpegWithOrientation encodes a w×h JPEG, black on the left half and white
// on the right, with an EXIF block that holds the given orientation, or
// without EXIF when orient is 0.
func jpegWithOrientation(t *testing.T, w, h, orient int) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			if x >= w/2 {
				img.SetGray(x, y, color.Gray{Y: 0xff})
			}
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	if orient == 0 {
		return b.Bytes()
	}
	tiff := []byte("MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00")
	binary.BigEndian.PutUint16(tiff[18:], uint16(orient))
	app1 := append([]byte("Exif\x00\x00"), tiff...)
	seg := []byte{0xff, 0xe1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(app1)+2))
	out := append([]byte{0xff, 0xd8}, seg...)
	out = append(out, app1...)
	return append(out, b.Bytes()[2:]...)
}
