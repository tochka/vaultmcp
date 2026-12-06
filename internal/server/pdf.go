package server

import (
	"bytes"
	"fmt"
	"math"
	"strings"

	"github.com/ledongthuc/pdf"
)

const readDefaultPages = 20

// readPDF returns the text of a PDF's pages; offset and limit count pages.
func readPDF(p, header string, data []byte, a ReadArgs) (text string, err error) {
	// The parser panics on some malformed files; one bad PDF must not take
	// the server down.
	defer func() {
		if r := recover(); r != nil {
			text, err = header+fmt.Sprintf("\nCannot extract text: malformed PDF (%v).\n", r), nil
		}
	}()
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return header + fmt.Sprintf("\nCannot extract text: %v.\n", err), nil
	}
	total := r.NumPage()
	start := max(a.Offset, 1)
	if start > total && total > 0 {
		return "", fmt.Errorf("%s has %d pages, offset %d is past the end", p, total, start)
	}
	limit := a.Limit
	if limit <= 0 {
		limit = readDefaultPages
	}
	end := min(total, start-1+limit)

	var body strings.Builder
	truncated, empty := false, true
	for i := start; i <= end; i++ {
		page := fmt.Sprintf("--- page %d\n%s\n", i, pageText(r.Page(i)))
		if body.Len()+len(page) > readMaxBytes && i > start {
			end, truncated = i-1, true
			break
		}
		if strings.TrimSpace(page[strings.IndexByte(page, '\n'):]) != "" {
			empty = false
		}
		body.WriteString(page)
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
	out := header + "\n" + body.String()
	if len(out) > readMaxBytes {
		out = strings.ToValidUTF8(out[:readMaxBytes], "") + "\n[page cut: output size limit reached]\n"
	}
	return out, nil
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
