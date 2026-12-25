package printapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	pdfengine "github.com/SORNISITH/pdf-engine"
)

// PageReader [Public]: returns width and height of every page of a PDF file, in mm.
type PageReader func(ctx context.Context, path string) ([][2]float64, error)

// Poppler [Public]: reads a PDF with the program pdfinfo from poppler-utils.
func Poppler(ctx context.Context, path string) ([][2]float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	pages, err := pdfengine.Poppler{}.Info(ctx, path)
	sizes := make([][2]float64, len(pages))
	for i, p := range pages {
		sizes[i] = [2]float64{p.W * 25.4 / 72, p.H * 25.4 / 72}
	}
	return sizes, err
}

// saveFile [Private]: saves the file of the customer in the order.
func (m *Module) saveFile(ctx context.Context, o *Order, file io.Reader, name string) error {
	id, kind, checks, err := m.store(ctx, *o, file)
	if err != nil {
		return err
	}
	name = strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`/\"`, r) {
			return '_'
		}
		return r
	}, strings.ToValidUTF8(filepath.Base(name), "_"))
	if letters := []rune(name); len(letters) > 200 {
		name = string(letters[len(letters)-200:])
	}
	o.FileID, o.FileName, o.FileType, o.Checks = id, name, kind, strings.Join(checks, "\n")
	return nil
}

// store [Private]: checks a PDF, JPEG or PNG file and saves it.
func (m *Module) store(ctx context.Context, o Order, file io.Reader) (id, kind string, checks []string, err error) {
	temp, err := os.CreateTemp("", "print-*")
	if err != nil {
		return "", "", nil, err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	size, err := io.Copy(temp, io.LimitReader(file, m.config.MaxSize+1))
	if err != nil {
		return "", "", nil, err
	}
	if size > m.config.MaxSize {
		return "", "", nil, &Error{http.StatusRequestEntityTooLarge, fmt.Sprintf("the file is too big, %d MB at most", m.config.MaxSize>>20)}
	}
	head := make([]byte, 512)
	n, _ := temp.ReadAt(head, 0)
	p, _ := m.product(o.Product)
	switch kind = http.DetectContentType(head[:n]); kind {
	case "application/pdf":
		checks, err = m.checkPDF(ctx, p, o, temp.Name())
	case "image/jpeg", "image/png":
		_, _ = temp.Seek(0, io.SeekStart)
		var info image.Config
		if info, _, err = image.DecodeConfig(temp); err == nil && (info.Width < 1 || info.Height < 1) {
			err = errFile
		}
		if err == nil {
			checks = checkImage(p, o, float64(info.Width), float64(info.Height))
		} else {
			err = &Error{http.StatusUnsupportedMediaType, errFile.Error()}
		}
	default:
		err = &Error{http.StatusUnsupportedMediaType, "send a PDF, JPEG or PNG file"}
	}
	if err != nil {
		return "", "", nil, err
	}
	if _, err = temp.Seek(0, io.SeekStart); err != nil {
		return "", "", nil, err
	}
	id = strings.ToLower(rand.Text())
	return id, kind, checks, m.config.Store.Save(ctx, id, temp)
}

// dropFile [Private]: deletes a file that no order needs.
func (m *Module) dropFile(ctx context.Context, id string) {
	if id == "" {
		return
	}
	if err := m.config.Store.Delete(context.WithoutCancel(ctx), id); err != nil {
		m.config.Logger.Error("print-api: delete a file", "file", id, "error", err)
	}
}

// sides [Private]: returns the long and the short side.
func sides(a, b float64) (float64, float64) { return max(a, b), min(a, b) }

// checkImage [Private]: finds a picture that is too small or has another shape.
func checkImage(p Product, o Order, w, h float64) (checks []string) {
	long, short := sides(w, h)
	paperLong, paperShort := sides(float64(o.W+2*p.Bleed), float64(o.H+2*p.Bleed))
	if dpi := int64(min(long/paperLong, short/paperShort) * 25.4); dpi < p.DPI*9/10 {
		checks = append(checks, fmt.Sprintf("The picture is too small: %d dots per inch, good is %d.", dpi, p.DPI))
	}
	if !near(long/short, paperLong/paperShort, 0.03) && !near(long/short, float64(max(o.W, o.H))/float64(min(o.W, o.H)), 0.03) {
		checks = append(checks, "The picture has another shape than the paper, a part will be cut off or stay white.")
	}
	return checks
}

// near [Private]: tells if two numbers differ less than this share.
func near(a, b, share float64) bool { return a < b*(1+share) && a > b*(1-share) }

// checkPDF [Private]: compares the pages with the job.
func (m *Module) checkPDF(ctx context.Context, p Product, o Order, path string) (checks []string, err error) {
	pages, err := m.config.Pages(ctx, path)
	if errors.Is(err, context.Canceled) {
		return nil, err
	}
	if err != nil || len(pages) == 0 {
		// A person in the shop looks at it, the customer can go on.
		m.config.Logger.Warn("print-api: read a PDF", "error", err)
		return []string{"The file could not be checked, the shop looks at it."}, nil
	}
	if p.Unit == Page && int64(len(pages)) != o.Pages {
		return nil, bad("the file has %d pages, you chose %d", len(pages), o.Pages)
	}
	cutLong, cutShort := sides(float64(o.W), float64(o.H))
	bleed := 2 * float64(p.Bleed)
	fits := func(a, b float64) bool { return a > b-1.5 && a < b+1.5 }
	other, noBleed := false, false
	for _, page := range pages {
		long, short := sides(page[0], page[1])
		switch {
		case bleed > 0 && fits(long, cutLong) && fits(short, cutShort):
			noBleed = true
		case !fits(long, cutLong+bleed) || !fits(short, cutShort+bleed):
			other = true
		}
	}
	if other {
		checks = append(checks, fmt.Sprintf("The pages are %.0f x %.0f mm, the paper is %d x %d mm.", pages[0][0], pages[0][1], o.W, o.H))
	}
	if noBleed {
		checks = append(checks, fmt.Sprintf("The color can end before the edge: add %d mm on every side.", p.Bleed))
	}
	return checks, nil
}

// open [Private]: reads a saved file.
func (m *Module) open(ctx context.Context, id string) (io.ReadCloser, error) {
	if id == "" {
		return io.NopCloser(bytes.NewReader(nil)), &Error{http.StatusNotFound, "there is no file"}
	}
	return m.config.Store.Open(ctx, id)
}
