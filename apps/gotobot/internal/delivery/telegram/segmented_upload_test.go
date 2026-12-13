package telegram

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/tg"

	"gotobot/internal/delivery"
	"gotobot/internal/media"
	"gotobot/internal/media/processrun"
	"gotobot/internal/scheduler/tasks"
)

type segmentedUploadTransport struct {
	bytes     int64
	publishes int
}

func (s *segmentedUploadTransport) Invoke(_ context.Context, in bin.Encoder, out bin.Decoder) error {
	switch request := in.(type) {
	case *tg.UploadSaveBigFilePartRequest:
		if len(request.Bytes) == 0 || len(request.Bytes) > 512*1024 {
			return fmt.Errorf("unexpected part size %d", len(request.Bytes))
		}
		s.bytes += int64(len(request.Bytes))
		out.(*tg.BoolBox).Bool = &tg.BoolTrue{}
		return nil
	case *tg.MessagesSendMediaRequest:
		s.publishes++
		return context.DeadlineExceeded
	default:
		return fmt.Errorf("unexpected MTProto request %T", request)
	}
}

func TestOfflineSegmentedTwoGiBRecordingAndLostPublishReceipt(t *testing.T) {
	if os.Getenv("GOTORELAY_TEST_2G") != "1" {
		t.Skip("set GOTORELAY_TEST_2G=1 with at least 5 GiB of temporary disk space")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "source.nut")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	runFFmpeg := func(args ...string) {
		t.Helper()
		options := processrun.Options{ResourceWeight: 60, MaxStderrBytes: 8192}
		result, err := processrun.RunWithOptions(ctx, options, ffmpeg, append([]string{"-nostdin", "-v", "error"}, args...)...)
		if err != nil {
			t.Fatalf("ffmpeg: %v: %s", err, result.Stderr)
		}
	}
	runFFmpeg("-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=30", "-frames:v", "1560",
		"-c:v", "rawvideo", "-threads", "1", "-pix_fmt", "yuv420p", source)

	hash := func(path string) (int64, [32]byte) {
		t.Helper()
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		h := sha256.New()
		size, err := media.CopyStream(ctx, h, f)
		if err != nil {
			t.Fatal(err)
		}
		return size, [32]byte(h.Sum(nil))
	}
	size, fingerprint := hash(source)
	if size < 2<<30 {
		t.Fatalf("fixture is only %d bytes", size)
	}
	runFFmpeg("-i", source, "-c", "copy", "-f", "segment", "-segment_time", "13",
		"-reset_timestamps", "1", filepath.Join(dir, "segment-%02d.nut"))
	segments, err := filepath.Glob(filepath.Join(dir, "segment-*.nut"))
	if err != nil || len(segments) != 4 {
		t.Fatalf("segment count=%d err=%v", len(segments), err)
	}

	transport := &segmentedUploadTransport{}
	api := tg.NewClient(transport)
	client := &Client{api: api, sender: message.NewSender(api)}
	var total int64
	for i, path := range segments {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		total += info.Size()
		if i != len(segments)-1 {
			if _, err := client.uploadFile(ctx, api, path); err != nil {
				t.Fatal(err)
			}
			continue
		}
		err = client.SendDocument(ctx, tasks.Target{Kind: tasks.PeerChat, ID: 1}, path, false)
		if err == nil || !delivery.IsUncertain(err) {
			t.Fatalf("lost publish receipt outcome: %v", err)
		}
	}
	if transport.publishes != 1 || transport.bytes != total || total < 2<<30 {
		t.Fatalf("publish count=%d, uploaded=%d, segment bytes=%d", transport.publishes, transport.bytes, total)
	}
	if after, afterSHA := hash(source); after != size || afterSHA != fingerprint {
		t.Fatal("interrupted publishing changed the original recording")
	}
	t.Logf("source=%d bytes, segments=%d, uploaded=%d bytes, publish attempts=%d, source SHA-256 unchanged", size, len(segments), total, transport.publishes)
}
