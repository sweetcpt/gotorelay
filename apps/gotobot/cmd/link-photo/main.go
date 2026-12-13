package main

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"

	"gotobot/internal/media"
)

const (
	// Telegram's photo path has a much smaller payload limit than document
	// uploads. Keep the original cached file intact and send a bounded JPEG
	// preview when the source image is too large for that path.
	replayPhotoMaxBytes     int64 = 10 * 1024 * 1024
	replayPhotoMaxDimension       = 4096
)

func prepareReplayPhoto(path string, maxBytes int64, maxDimension int) (string, func(), error) {
	if maxBytes <= 0 {
		maxBytes = replayPhotoMaxBytes
	}
	if maxDimension <= 0 {
		maxDimension = replayPhotoMaxDimension
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", func() {}, err
	}
	if info.Size() <= maxBytes {
		return path, func() {}, nil
	}

	var source image.Image
	file, err := os.Open(path)
	if err != nil {
		return "", func() {}, err
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		source, err = jpeg.Decode(file)
	case ".png":
		source, err = png.Decode(file)
	default:
		err = fmt.Errorf("oversized replay preview does not support %s", filepath.Ext(path))
	}
	closeErr := file.Close()
	if err == nil && closeErr != nil {
		err = closeErr
	}
	if err != nil {
		return "", func() {}, fmt.Errorf("decode oversized replay photo: %w", err)
	}

	dimension := maxDimension
	bounds := source.Bounds()
	if largest := maxInt(bounds.Dx(), bounds.Dy()); largest < dimension {
		dimension = largest
	}
	for dimension >= 32 {
		candidate := resizeReplayImage(source, dimension)
		for _, quality := range []int{85, 75, 65, 55, 45} {
			data, encodeErr := encodeReplayJPEG(candidate, quality)
			if encodeErr != nil {
				return "", func() {}, fmt.Errorf("encode replay photo preview: %w", encodeErr)
			}
			if int64(len(data)) > maxBytes {
				continue
			}
			preview, cleanup, writeErr := writeReplayPreview(data)
			if writeErr != nil {
				return "", func() {}, writeErr
			}
			return preview, cleanup, nil
		}
		dimension /= 2
	}
	return "", func() {}, fmt.Errorf("replay photo preview remains larger than %d bytes", maxBytes)
}

func encodeReplayJPEG(source image.Image, quality int) ([]byte, error) {
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, source, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func writeReplayPreview(data []byte) (string, func(), error) {
	file, err := os.CreateTemp("", "tgbot-replay-preview-*.jpg")
	if err != nil {
		return "", func() {}, fmt.Errorf("create replay photo preview: %w", err)
	}
	path := file.Name()
	cleanup := func() { _ = os.Remove(path) }
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		cleanup()
		return "", func() {}, fmt.Errorf("write replay photo preview: %w", err)
	}
	if err := file.Close(); err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("close replay photo preview: %w", err)
	}
	return path, cleanup, nil
}

func resizeReplayImage(source image.Image, maxDimension int) image.Image {
	bounds := source.Bounds()
	largest := maxInt(bounds.Dx(), bounds.Dy())
	if largest <= maxDimension {
		return source
	}
	width := bounds.Dx() * maxDimension / largest
	height := bounds.Dy() * maxDimension / largest
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	destination := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		sourceY := bounds.Min.Y + y*bounds.Dy()/height
		for x := 0; x < width; x++ {
			sourceX := bounds.Min.X + x*bounds.Dx()/width
			destination.Set(x, y, source.At(sourceX, sourceY))
		}
	}
	return destination
}

func maxInt(left, right int) int {
	if left > right {
		return left
	}
	return right
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "input and output paths are required")
		os.Exit(2)
	}
	preview, cleanup, err := prepareReplayPhoto(os.Args[1], replayPhotoMaxBytes, replayPhotoMaxDimension)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer cleanup()
	data, err := media.ReadBoundedFile(preview, replayPhotoMaxBytes)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(os.Args[2], data, 0600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("BOUNDED_PREVIEW_BYTES=%d\n", len(data))
}
