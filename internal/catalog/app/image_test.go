package app_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/akarso/vod/internal/catalog/app"
	"github.com/akarso/vod/internal/catalog/domain"
)

var (
	red  = color.RGBA{255, 0, 0, 255}
	blue = color.RGBA{0, 0, 255, 255}
)

// halves is a w×h image: red left half, blue right half.
func halves(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := red
			if x >= w/2 {
				c = blue
			}
			img.Set(x, y, c)
		}
	}
	return img
}

func encodeJPEG(t testing.TB, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func encodePNG(t testing.TB, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// exifOwner is the device owner name a phone writes into EXIF (tag Artist).
const exifOwner = "Jan Kowalski"

// withExif inserts an APP1 Exif segment right after SOI, as a phone does: IFD0 with
// Orientation, Artist and a pointer to a GPS IFD (latitude 52°13'N).
func withExif(t testing.TB, jpg []byte, orientation uint16) []byte {
	t.Helper()
	be := binary.BigEndian
	entry := func(tag, typ uint16, count, value uint32) []byte {
		e := make([]byte, 12)
		be.PutUint16(e[0:], tag)
		be.PutUint16(e[2:], typ)
		be.PutUint32(e[4:], count)
		be.PutUint32(e[8:], value)
		return e
	}
	// Layout (offsets from the TIFF header): 8 IFD0 (3 entries) = 8+2+36+4 = 50,
	// 50 artist text, then GPS IFD, then its rationals.
	artist := append([]byte(exifOwner), 0)
	artistOff := uint32(50)
	gpsOff := artistOff + uint32(len(artist))
	ratOff := gpsOff + 2 + 2*12 + 4

	tiff := []byte{'M', 'M', 0, 42, 0, 0, 0, 8}
	tiff = append(tiff, 0, 3)
	tiff = append(tiff, entry(0x0112, 3, 1, uint32(orientation)<<16)...) // SHORT, left-justified
	tiff = append(tiff, entry(0x013B, 2, uint32(len(artist)), artistOff)...)
	tiff = append(tiff, entry(0x8825, 4, 1, gpsOff)...)
	tiff = append(tiff, 0, 0, 0, 0)
	tiff = append(tiff, artist...)
	tiff = append(tiff, 0, 2)
	tiff = append(tiff, entry(0x0001, 2, 2, uint32('N')<<24)...)
	tiff = append(tiff, entry(0x0002, 5, 3, ratOff)...)
	tiff = append(tiff, 0, 0, 0, 0)
	for _, v := range []uint32{52, 1, 13, 1, 0, 1} {
		tiff = be.AppendUint32(tiff, v)
	}

	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	be.PutUint16(seg[2:], uint16(len(payload)+2))
	seg = append(seg, payload...)

	out := append([]byte{}, jpg[:2]...)
	out = append(out, seg...)
	return append(out, jpg[2:]...)
}

func storedOnly(t *testing.T, store *fakeStore) []byte {
	t.Helper()
	if len(store.files) != 1 {
		t.Fatalf("stored files = %d, want 1", len(store.files))
	}
	for _, b := range store.files {
		return b
	}
	return nil
}

func addImage(t *testing.T, data []byte) ([]byte, error) {
	t.Helper()
	ed, repo, store := newEditor(t)
	repo.put(domain.AdminTitle{ID: "a", Slug: "wesele", Version: 1})
	if err := ed.AddImage(context.Background(), "a", 1, bytes.NewReader(data)); err != nil {
		if len(store.files) != 0 || len(repo.calls) != 0 {
			t.Fatalf("rejected upload left calls %v", repo.calls)
		}
		return nil, err
	}
	return storedOnly(t, store), nil
}

func TestAddImage_JPEGLosesExifGPSAndOwner(t *testing.T) {
	in := withExif(t, encodeJPEG(t, halves(32, 16)), 1)
	if !bytes.Contains(in, []byte(exifOwner)) || !bytes.Contains(in, []byte("Exif\x00\x00")) {
		t.Fatal("fixture has no EXIF")
	}
	if _, err := jpeg.Decode(bytes.NewReader(in)); err != nil {
		t.Fatalf("fixture is not a valid JPEG: %v", err)
	}
	out, err := addImage(t, in)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("Exif")) || bytes.Contains(out, []byte(exifOwner)) || bytes.Contains(out, []byte{0xFF, 0xE1}) {
		t.Fatal("stored JPEG still carries EXIF")
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("stored file is not a JPEG: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 32 || b.Dy() != 16 {
		t.Fatalf("size = %v", b)
	}
}

// near reports whether c is close to want (JPEG is lossy).
func near(c color.Color, want color.RGBA) bool {
	r, g, b, _ := c.RGBA()
	d := func(a uint32, w uint8) bool { return int(a>>8)-int(w) < 40 && int(w)-int(a>>8) < 40 }
	return d(r, want.R) && d(g, want.G) && d(b, want.B)
}

func TestAddImage_JPEGOrientationIsApplied(t *testing.T) {
	// Stored landscape 32×16 (red left, blue right) with "rotate 90° clockwise to display".
	// Displayed: portrait 16×32, red on top, blue at the bottom.
	out, err := addImage(t, withExif(t, encodeJPEG(t, halves(32, 16)), 6))
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 16 || b.Dy() != 32 {
		t.Fatalf("size = %v, want 16×32", b)
	}
	if top, bottom := img.At(8, 4), img.At(8, 28); !near(top, red) || !near(bottom, blue) {
		t.Fatalf("top = %v, bottom = %v; want red over blue", top, bottom)
	}
}

func TestAddImage_JPEGEveryOrientation(t *testing.T) {
	// Where the red half ends up once displayed, for each EXIF orientation.
	cases := []struct {
		o          uint16
		w, h       int
		redX, redY int // a point that must be red
	}{
		{1, 32, 16, 4, 8}, {2, 32, 16, 28, 8}, {3, 32, 16, 28, 8}, {4, 32, 16, 4, 8},
		{5, 16, 32, 8, 4}, {6, 16, 32, 8, 4}, {7, 16, 32, 8, 28}, {8, 16, 32, 8, 28},
	}
	for _, c := range cases {
		out, err := addImage(t, withExif(t, encodeJPEG(t, halves(32, 16)), c.o))
		if err != nil {
			t.Fatalf("orientation %d: %v", c.o, err)
		}
		img, _ := jpeg.Decode(bytes.NewReader(out))
		if b := img.Bounds(); b.Dx() != c.w || b.Dy() != c.h || !near(img.At(c.redX, c.redY), red) {
			t.Errorf("orientation %d: size %v, (%d,%d) = %v", c.o, b, c.redX, c.redY, img.At(c.redX, c.redY))
		}
	}
}

// withPNGText inserts a tEXt chunk after IHDR (8-byte signature + 25-byte IHDR chunk).
func withPNGText(t testing.TB, p []byte, key, value string) []byte {
	t.Helper()
	data := append([]byte(key+"\x00"), value...)
	chunk := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	chunk = append(chunk, "tEXt"...)
	chunk = append(chunk, data...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
	out := append([]byte{}, p[:33]...)
	out = append(out, chunk...)
	return append(out, p[33:]...)
}

func TestAddImage_PNGLosesTextChunks(t *testing.T) {
	in := withPNGText(t, encodePNG(t, halves(8, 8)), "Author", exifOwner)
	if _, err := png.Decode(bytes.NewReader(in)); err != nil {
		t.Fatalf("fixture is not a valid PNG: %v", err)
	}
	out, err := addImage(t, in)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("tEXt")) || bytes.Contains(out, []byte(exifOwner)) {
		t.Fatal("stored PNG still carries text metadata")
	}
	if _, err := png.Decode(bytes.NewReader(out)); err != nil {
		t.Fatalf("stored file is not a PNG: %v", err)
	}
}

func TestAddImage_DimensionsCapped(t *testing.T) {
	for name, data := range map[string][]byte{
		"jpeg wide": encodeJPEG(t, image.NewGray(image.Rect(0, 0, app.MaxImageSide+1, 1))),
		"png tall":  encodePNG(t, image.NewGray(image.Rect(0, 0, 1, app.MaxImageSide+1))),
	} {
		if _, err := addImage(t, data); !errors.Is(err, app.ErrImageDimensions) {
			t.Errorf("%s: err = %v, want ErrImageDimensions", name, err)
		}
	}
	if _, err := addImage(t, encodePNG(t, image.NewGray(image.Rect(0, 0, app.MaxImageSide, 1)))); err != nil {
		t.Fatalf("exactly %d px: %v", app.MaxImageSide, err)
	}
}

func TestAddImage_WebPRefused(t *testing.T) {
	webp := append([]byte("RIFF\x10\x00\x00\x00WEBPVP8 "), make([]byte, 64)...)
	if _, err := addImage(t, webp); !errors.Is(err, app.ErrImageWebP) {
		t.Fatalf("err = %v, want ErrImageWebP", err)
	}
}

func TestAddImage_BrokenImageIsWrongType(t *testing.T) {
	jpg := encodeJPEG(t, halves(32, 16))
	if _, err := addImage(t, jpg[:len(jpg)/2]); !errors.Is(err, domain.ErrImageType) {
		t.Fatalf("truncated JPEG err = %v, want ErrImageType", err)
	}
	if _, err := addImage(t, append([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}, make([]byte, 100)...)); !errors.Is(err, domain.ErrImageType) {
		t.Fatalf("PNG signature only err = %v, want ErrImageType", err)
	}
}
