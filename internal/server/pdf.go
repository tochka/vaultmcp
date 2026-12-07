package server

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"math"
	"strings"

	"github.com/ledongthuc/pdf"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	pdfcpu "github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

const (
	readDefaultPages = 20
	pdfMaxImages     = 8
	// Smaller pictures are bullets, rules and other decoration.
	pdfMinImageSide = 16
)

func init() {
	// Otherwise pdfcpu creates a config folder in the user's home, which
	// the scratch image does not have.
	pdfcpu.DisableConfigDir()
}

// readPDF returns the text of a PDF's pages with a marker for each picture
// in them, and the pictures themselves while they fit in the answer; offset
// and limit count pages.
func readPDF(p, header string, data []byte, a ReadArgs) (text string, imgs []*mcp.ImageContent, err error) {
	// The parser panics on some malformed files; one bad PDF must not take
	// the server down.
	defer func() {
		if r := recover(); r != nil {
			text, imgs, err = header+fmt.Sprintf("\nCannot extract text: malformed PDF (%v).\n", r), nil, nil
		}
	}()
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return header + fmt.Sprintf("\nCannot extract text: %v.\n", err), nil, nil
	}
	total := r.NumPage()
	start := max(a.Offset, 1)
	if start > total && total > 0 {
		return "", nil, fmt.Errorf("%s has %d pages, offset %d is past the end", p, total, start)
	}
	limit := a.Limit
	if limit <= 0 {
		limit = readDefaultPages
	}
	end := min(total, start-1+limit)
	pics, picErr := pdfImages(data, start, end)

	var body strings.Builder
	truncated, empty := false, true
	imgBytes := 0
	seen := map[int]int{} // image object → page it was first shown on
	for i := start; i <= end; i++ {
		var page strings.Builder
		fmt.Fprintf(&page, "--- page %d\n", i)
		txt := pageText(r.Page(i))
		if txt != "" {
			empty = false
			page.WriteString(txt + "\n")
		}
		var pageImgs []*mcp.ImageContent
		for _, pic := range pics[i] {
			if pic.w < pdfMinImageSide && pic.h < pdfMinImageSide {
				continue
			}
			size := fmt.Sprintf("%d×%d", pic.w, pic.h)
			if first, ok := seen[pic.obj]; ok {
				fmt.Fprintf(&page, "[image %s, the same as on page %d]\n", size, first)
				continue
			}
			seen[pic.obj] = i
			if pic.mime == "" {
				fmt.Fprintf(&page, "[image %s: %s, cannot be shown]\n", size, pic.format)
				continue
			}
			room := imageMaxBytes - body.Len() - page.Len() - imgBytes
			if len(imgs)+len(pageImgs) >= pdfMaxImages || room < 32<<10 {
				fmt.Fprintf(&page, "[image %s: not returned, this answer is full: read with offset %d and limit 1]\n", size, i)
				continue
			}
			img, _, err := fitImage(pic.mime, pic.data, image.Config{Width: pic.w, Height: pic.h}, min(room, imageMaxBytes))
			if err != nil {
				fmt.Fprintf(&page, "[image %s: cannot be returned: %v]\n", size, err)
				continue
			}
			pageImgs = append(pageImgs, img)
			imgBytes += len(img.Data)
			fmt.Fprintf(&page, "[image %s: picture %d below]\n", size, len(imgs)+len(pageImgs))
		}
		if body.Len()+page.Len() > readMaxBytes && i > start {
			end, truncated = i-1, true
			break
		}
		body.WriteString(page.String())
		imgs = append(imgs, pageImgs...)
	}
	header += fmt.Sprintf(" · pages %d–%d of %d", start, end, total)
	if end < total {
		hint := "more pages follow"
		if truncated {
			hint = "output size limit reached"
		}
		header += fmt.Sprintf(" (%s: read again with offset %d)", hint, end+1)
	}
	if empty {
		header += "\nThese pages have no text layer: the PDF is probably scanned images."
	}
	if picErr != nil {
		header += fmt.Sprintf("\nPictures could not be extracted: %v.", picErr)
	}
	out := header + "\n" + body.String()
	if len(out) > readMaxBytes {
		out = strings.ToValidUTF8(out[:readMaxBytes], "") + "\n[page cut: output size limit reached]\n"
	}
	return out, imgs, nil
}

type pdfImage struct {
	obj    int
	format string // as pdfcpu names it: jpg, png, tif, jpx…
	mime   string // "" when the client cannot show the format
	data   []byte
	w, h   int
}

// pdfImages extracts the pictures of pages from–to, by page.
func pdfImages(data []byte, from, to int) (pics map[int][]pdfImage, err error) {
	defer func() {
		if r := recover(); r != nil {
			pics, err = nil, fmt.Errorf("malformed PDF (%v)", r)
		}
	}()
	pics = map[int][]pdfImage{}
	pages := []string{fmt.Sprintf("%d-%d", from, to)}
	err = pdfcpu.ExtractImages(context.Background(), bytes.NewReader(data), pages, func(img model.Image, _ bool, _ int) error {
		if img.Thumb || img.IsImgMask {
			return nil
		}
		b, err := io.ReadAll(img)
		if err != nil {
			return err
		}
		pic := pdfImage{obj: img.ObjNr, format: img.FileType, data: b, w: img.Width, h: img.Height}
		switch img.FileType {
		case "jpg":
			pic.mime = "image/jpeg"
		case "png":
			pic.mime = "image/png"
		}
		if pic.mime != "" {
			cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
			if err != nil {
				pic.mime = ""
			} else {
				pic.w, pic.h = cfg.Width, cfg.Height
			}
		}
		pics[img.PageNr] = append(pics[img.PageNr], pic)
		return nil
	}, model.NewDefaultConfiguration())
	return pics, err
}

// pageText joins the glyphs of a page into lines. The library's own
// GetPlainText passes its line breaks through the font's encoding, so with
// subset fonts a newline comes out as a random letter; the glyph positions
// are reliable, so lines are rebuilt from them: a new line starts where the
// baseline moves, and a space goes where the gap between glyphs is wide.
func pageText(p pdf.Page) string {
	var b strings.Builder
	var prev pdf.Text
	for i, t := range p.Content().Text {
		if i > 0 {
			size := math.Max(prev.FontSize, 1)
			switch {
			case math.Abs(t.Y-prev.Y) > size/2:
				b.WriteByte('\n')
			case t.X-(prev.X+prev.W) > size/4 && t.S != " " && prev.S != " ":
				b.WriteByte(' ')
			}
		}
		b.WriteString(t.S)
		prev = t
	}
	return strings.TrimSpace(b.String())
}
