package domain

import (
	"errors"
	"path"
	"slices"
	"strings"
	"time"
)

// AssetState is the lifecycle state of an uploaded recording.
type AssetState string

const (
	// StateUploaded: the original is stored and waits for encoding.
	StateUploaded AssetState = "uploaded"
	// StateEncoded: the quality ladder is encoded and waits for packaging.
	StateEncoded AssetState = "encoded"
	// StateReady: packaged for streaming; viewers watch it. A title has
	// at most one, and a newer upload keeps it until that one is ready.
	StateReady AssetState = "ready"
	// StateSuperseded: a newer upload for the same title replaced it.
	StateSuperseded AssetState = "superseded"
)

// Asset is one uploaded recording of a title. A title has at most one
// current asset: its newest one that is not superseded.
type Asset struct {
	ID           string
	TitleID      string
	State        AssetState
	OriginalKey  string
	OriginalName string
	SizeBytes    int64
	UploadID     string
	UploadedBy   string
	CreatedAt    time.Time

	// Set once the source is probed (zero before).
	DurationMS    int64
	Width, Height int
	HasAudio      bool
}

// Limits bound what an upload may take: its size, and the disk space it
// must leave free.
type Limits struct {
	MaxBytes     int64
	ReserveBytes int64
}

var (
	ErrFileType        = errors.New("media: file type not accepted")
	ErrTooLarge        = errors.New("media: file too large")
	ErrNoSpace         = errors.New("media: not enough disk space")
	ErrUnknownTitle    = errors.New("media: unknown title")
	ErrUploadsDisabled = errors.New("media: uploads disabled")
)

var videoExts = map[string]bool{
	"mp4": true, "mov": true, "mkv": true, "mxf": true,
	"m4v": true, "webm": true, "avi": true,
}

// CheckUpload decides whether an upload may start. It returns the file's
// extension in lower case, without the dot.
func CheckUpload(filename string, size, free int64, l Limits) (string, error) {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(filename), "."))
	if !videoExts[ext] {
		return "", ErrFileType
	}
	if size <= 0 || size > l.MaxBytes {
		return "", ErrTooLarge
	}
	if free-l.ReserveBytes < size {
		return "", ErrNoSpace
	}
	return ext, nil
}

// OriginalKey is where an upload's original is stored. It is derived from
// the tus upload id, so a repeated finish lands on the same file.
func OriginalKey(uploadID, ext string) string {
	return "originals/" + uploadID + "." + ext
}

// VideoExtensions lists the accepted extensions, sorted.
func VideoExtensions() []string {
	out := make([]string, 0, len(videoExts))
	for e := range videoExts {
		out = append(out, e)
	}
	slices.Sort(out)
	return out
}
