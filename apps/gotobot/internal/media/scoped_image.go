package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"gotobot/internal/media/processrun"
)

// ValidateScopedImage validates untrusted image data outside the Go heap.
// The existing 24-megapixel admission limit is retained pending measured
// memory acceptance for larger images.
func ValidateScopedImage(ctx context.Context, path, ext, probePath, ffmpegPath string) error {
	f, err := os.Open(path)
	if err != nil {
		return errors.New("image unavailable")
	}
	var header [8]byte
	_, err = io.ReadFull(f, header[:])
	_ = f.Close()
	if err != nil {
		return errors.New("image header")
	}
	codec := ""
	switch ext {
	case ".png":
		if bytes.Equal(header[:], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}) {
			codec = "png"
		}
	case ".jpg", ".jpeg":
		if bytes.Equal(header[:3], []byte{0xff, 0xd8, 0xff}) {
			codec = "mjpeg"
		}
	}
	if codec == "" {
		return errors.New("image format")
	}
	probe := strings.TrimSpace(probePath)
	if probe == "" {
		probe = "ffprobe"
	}
	ffmpeg := strings.TrimSpace(ffmpegPath)
	if ffmpeg == "" {
		ffmpeg = "ffmpeg"
	}
	probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	result, err := processrun.RunWithOptions(probeCtx, processrun.Options{MaxStdoutBytes: 4096, MaxStderrBytes: 4096, ResourceWeight: 5}, probe, "-v", "error", "-protocol_whitelist", "file", "-select_streams", "v:0", "-show_entries", "stream=codec_name,width,height", "-of", "json", path)
	if err != nil {
		return errors.New("image probe failed")
	}
	var metadata struct {
		Streams []struct {
			Codec  string `json:"codec_name"`
			Width  int    `json:"width"`
			Height int    `json:"height"`
		} `json:"streams"`
	}
	if err := json.Unmarshal([]byte(result.Stdout), &metadata); err != nil || len(metadata.Streams) != 1 {
		return errors.New("image metadata")
	}
	stream := metadata.Streams[0]
	if stream.Codec != codec || stream.Width < 1 || stream.Height < 1 || stream.Width > 10000 || stream.Height > 10000 || int64(stream.Width)*int64(stream.Height) > 24_000_000 {
		return errors.New("image dimensions or codec")
	}
	decodeCtx, cancelDecode := context.WithTimeout(ctx, 20*time.Second)
	defer cancelDecode()
	_, err = processrun.RunWithOptions(decodeCtx, processrun.Options{MaxStdoutBytes: 4096, MaxStderrBytes: 4096, ResourceWeight: 60}, ffmpeg, "-v", "error", "-xerror", "-nostdin", "-threads", "1", "-protocol_whitelist", "file,pipe", "-i", path, "-frames:v", "1", "-f", "null", "-")
	if err != nil {
		return errors.New("image validation failed")
	}
	return nil
}
