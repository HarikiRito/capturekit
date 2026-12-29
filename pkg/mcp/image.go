package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png" // screenshots
	"os"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxSide is the longest side of an image sent to the agent; the file on disk keeps its size.
const maxSide = 1500

// written returns the image paths in a command's output: sim and browser print one as text or JSON, annotate one per line.
func written(out string) []string {
	var js struct {
		Path string
		Data struct{ Path string }
	}
	var paths []string
	if json.Unmarshal([]byte(out), &js) == nil {
		paths = []string{js.Path, js.Data.Path}
	} else {
		for line := range strings.Lines(out) {
			for _, prefix := range []string{"saved ", "ok ", "Screenshot saved to "} {
				if p, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
					paths = append(paths, p)
				}
			}
		}
	}
	return slices.DeleteFunc(paths, func(p string) bool {
		return !slices.Contains([]string{".png", ".jpg", ".jpeg"}, strings.ToLower(filepath.Ext(p)))
	})
}

// imageContent returns the image with its full path and size, or a text saying why it cannot be shown.
func imageContent(path string) []sdk.Content {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	data, full, shown, err := shrink(abs)
	if err != nil {
		return []sdk.Content{&sdk.TextContent{Text: fmt.Sprintf("cannot show %s: %v", abs, err)}}
	}
	note := fmt.Sprintf("image file: %s (%dx%d pixels)", abs, full.X, full.Y)
	if full != shown {
		note += fmt.Sprintf("; shown at %dx%d, multiply coordinates read from it by %.3f", shown.X, shown.Y, float64(full.X)/float64(shown.X))
	}
	return []sdk.Content{&sdk.TextContent{Text: note}, &sdk.ImageContent{Data: data, MIMEType: "image/jpeg"}}
}

// shrink returns the image as a JPEG no larger than maxSide, with its size before and after.
func shrink(path string) (data []byte, full, shown image.Point, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, full, shown, err
	}
	defer func() { _ = f.Close() }()
	src, _, err := image.Decode(f)
	if err != nil {
		return nil, full, shown, err
	}
	full = src.Bounds().Size()
	img := image.NewRGBA(image.Rectangle{Max: full})
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src) // JPEG has no transparency
	draw.Draw(img, img.Bounds(), src, src.Bounds().Min, draw.Over)
	img = scale(img)
	var buf bytes.Buffer
	err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90})
	return buf.Bytes(), full, img.Bounds().Size(), err
}

// scale averages blocks of pixels so that the longest side is at most maxSide.
func scale(src *image.RGBA) *image.RGBA {
	size := src.Bounds().Size()
	long := max(size.X, size.Y)
	if long <= maxSide {
		return src
	}
	w, h := max(1, size.X*maxSide/long), max(1, size.Y*maxSide/long)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		y0, y1 := y*size.Y/h, (y+1)*size.Y/h
		for x := range w {
			x0, x1 := x*size.X/w, (x+1)*size.X/w
			var r, g, b int
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					p := src.Pix[src.PixOffset(sx, sy):]
					r, g, b = r+int(p[0]), g+int(p[1]), b+int(p[2])
				}
			}
			n := (y1 - y0) * (x1 - x0)
			dst.SetRGBA(x, y, color.RGBA{uint8(r / n), uint8(g / n), uint8(b / n), 255}) // #nosec G115 -- an average of bytes is a byte
		}
	}
	return dst
}
