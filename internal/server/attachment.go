package server

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	_ "image/gif" // decoders for image.DecodeConfig
	"image/jpeg"
	_ "image/png"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/disintegration/imaging"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	_ "golang.org/x/image/webp"

	"github.com/tochka/vaultmcp/internal/vault"
)

const (
	// imageMaxBytes keeps a base64 image with its header under the ~1 MB
	// that MCP clients accept for one tool result.
	imageMaxBytes = 700 << 10
	// imageMaxSide is the longest side Claude uses; it scales larger images
	// down itself, so sending more only costs bytes.
	imageMaxSide = 1568
)

// imageTypes are the image formats MCP clients pass on to the model.
var imageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// fileType returns the MIME type of a file from its name and content.
func fileType(name string, data []byte) string {
	sniffed, _, _ := strings.Cut(http.DetectContentType(data), ";")
	// The content wins for images and PDFs: clients reject an image whose
	// declared type does not match its bytes, and a renamed file is common.
	if strings.HasPrefix(sniffed, "image/") || sniffed == "application/pdf" {
		return sniffed
	}
	if t, _, _ := strings.Cut(mime.TypeByExtension(strings.ToLower(path.Ext(name))), ";"); t != "" {
		return t
	}
	return sniffed
}

// readBinary answers read for a file that is not text: an image for the
// formats the model can see, the text and pictures of a PDF, otherwise a
// description of the file.
func readBinary(p string, data []byte, a ReadArgs) (string, []*mcp.ImageContent, error) {
	typ := fileType(p, data)
	header := fmt.Sprintf("%s · %s · %s · etag %s", p, typ, humanSize(len(data)), vault.ETag(data))
	if typ == "application/pdf" {
		return readPDF(p, header, data, a)
	}
	if !imageTypes[typ] {
		return header + "\nA binary file: read returns only its type and size.\n", nil, nil
	}
	text, img := readImage(header, typ, data)
	if img == nil {
		return text, nil, nil
	}
	return text, []*mcp.ImageContent{img}, nil
}

func readImage(header, typ string, data []byte) (string, *mcp.ImageContent) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return header + fmt.Sprintf("\nCannot be decoded: %v\n", err), nil
	}
	header += fmt.Sprintf(" · %d×%d", cfg.Width, cfg.Height)
	img, note, err := fitImage(typ, data, cfg, imageMaxBytes)
	if err != nil {
		return header + fmt.Sprintf("\nCannot be returned: %v\n", err), nil
	}
	if note != "" {
		header += "\nReturned as " + note + "."
	}
	return header + "\n", img
}

// fitImage returns the image as the client accepts it, in at most maxBytes,
// and a note on how it was changed ("" when it goes as it is).
func fitImage(typ string, data []byte, cfg image.Config, maxBytes int) (*mcp.ImageContent, string, error) {
	// A JPEG with EXIF is always re-encoded: cameras store the rotation in
	// EXIF rather than in the pixels, and the client may ignore it. This also
	// keeps the photo's GPS position and camera details out of the answer.
	exif := typ == "image/jpeg" && bytes.Contains(data[:min(len(data), 64<<10)], []byte("Exif\x00\x00"))
	if len(data) <= maxBytes && max(cfg.Width, cfg.Height) <= imageMaxSide && !exif {
		return &mcp.ImageContent{Data: data, MIMEType: typ}, "", nil
	}
	out, w, h, err := shrink(data, maxBytes)
	if err != nil {
		return nil, "", err
	}
	return &mcp.ImageContent{Data: out, MIMEType: "image/jpeg"}, fmt.Sprintf("%d×%d JPEG, %s", w, h, humanSize(len(out))), nil
}

// shrink decodes an image, turns it upright and re-encodes it as a JPEG of
// at most imageMaxSide and maxBytes, lowering the size until it fits.
func shrink(data []byte, maxBytes int) ([]byte, int, int, error) {
	src, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err != nil {
		return nil, 0, 0, err
	}
	// JPEG has no transparency: put the image on white, or transparent
	// pixels come out black.
	b := src.Bounds()
	src = imaging.Overlay(imaging.New(b.Dx(), b.Dy(), color.White), src, image.Point{}, 1)
	side := imageMaxSide
	for {
		img := src
		if max(b.Dx(), b.Dy()) > side {
			img = imaging.Fit(src, side, side, imaging.Lanczos)
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
			return nil, 0, 0, err
		}
		if buf.Len() <= maxBytes {
			return buf.Bytes(), img.Bounds().Dx(), img.Bounds().Dy(), nil
		}
		if side < 128 {
			return nil, 0, 0, fmt.Errorf("does not fit in %s", humanSize(maxBytes))
		}
		side = side * 3 / 4
	}
}

func humanSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d B", n)
}
