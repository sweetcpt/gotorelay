package telegram

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/tg"
	"gotobot/internal/scheduler/tasks"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

type offlineParts struct {
	active    atomic.Int32
	count     atomic.Int32
	interrupt int32
}

func (p *offlineParts) UploadSaveFilePart(context.Context, *tg.UploadSaveFilePartRequest) (bool, error) {
	return false, errors.New("unexpected small-file transfer")
}
func (p *offlineParts) UploadSaveBigFilePart(_ context.Context, r *tg.UploadSaveBigFilePartRequest) (bool, error) {
	if p.active.Add(1) != 1 {
		return false, errors.New("parallel part transfer")
	}
	defer p.active.Add(-1)
	n := p.count.Add(1)
	if len(r.Bytes) != 512*1024 || int32(r.FilePart) != n-1 {
		return false, fmt.Errorf("invalid part %d size %d", r.FilePart, len(r.Bytes))
	}
	if n == p.interrupt {
		return false, errors.New("offline transport interruption")
	}
	return true, nil
}
func TestOfflineMTProtoParts(t *testing.T) {
	size := int64(16 << 20)
	if os.Getenv("GOTORELAY_TEST_2G") == "1" {
		size = 2 << 30
	}
	path := filepath.Join(t.TempDir(), "fixture.ts")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(size); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	c := &Client{}
	p := &offlineParts{}
	if _, err = c.uploadFile(t.Context(), p, path); err != nil {
		t.Fatal(err)
	}
	if int64(p.count.Load()) != size/(512*1024) {
		t.Fatal("wrong part count")
	}
	t.Logf("uploaded %d bytes in %d parts", size, p.count.Load())
	failed := &offlineParts{interrupt: 4}
	if _, err = c.uploadFile(t.Context(), failed, path); err == nil || failed.count.Load() != 4 {
		t.Fatalf("unexpected interrupted result %v count=%d", err, failed.count.Load())
	}
	if info, err := os.Stat(path); err != nil || info.Size() != size {
		t.Fatal("lost source")
	}
}

// localMockMTProtoTransport implements tg.Invoker so tests exercise the real
// gotd/td uploader and message.Sender against an in-process mock without network I/O.
type localMockMTProtoTransport struct {
	failFirstPartInvalid atomic.Bool
	smallParts           atomic.Int32
	sentPhotos           atomic.Int32
}

func (m *localMockMTProtoTransport) Invoke(_ context.Context, in bin.Encoder, out bin.Decoder) error {
	switch req := in.(type) {
	case *tg.UploadSaveFilePartRequest:
		if len(req.Bytes) == 0 {
			return errors.New("empty file part rejected")
		}
		if m.failFirstPartInvalid.CompareAndSwap(true, false) {
			return errors.New("rpcDoRequest: rpc error code 400: FILE_PARTS_INVALID")
		}
		m.smallParts.Add(1)
		out.(*tg.BoolBox).Bool = &tg.BoolTrue{}
		return nil
	case *tg.MessagesSendMediaRequest:
		if _, ok := req.Media.(*tg.InputMediaUploadedPhoto); ok {
			m.sentPhotos.Add(1)
		}
		out.(*tg.UpdatesBox).Updates = &tg.Updates{}
		return nil
	default:
		return fmt.Errorf("unexpected MTProto request %T", req)
	}
}

func TestOfflineMTProtoResumeAfterInvalidPartsAndReplayCover(t *testing.T) {
	dir := t.TempDir()
	coverPath := filepath.Join(dir, "cover.png")
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(coverPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	transport := &localMockMTProtoTransport{}
	transport.failFirstPartInvalid.Store(true)
	api := tg.NewClient(transport)
	client := &Client{api: api, sender: message.NewSender(api)}

	// Exercises real gotd/td uploader retry recovery on FILE_PARTS_INVALID + SendReplayMedia photo/cover path.
	if err := client.SendReplayMedia(t.Context(), tasks.Target{Kind: tasks.PeerChat, ID: 1}, coverPath, "cover caption", false); err != nil {
		t.Fatalf("SendReplayMedia failed after FILE_PARTS_INVALID retry: %v", err)
	}
	if transport.smallParts.Load() < 1 || transport.sentPhotos.Load() != 1 {
		t.Fatalf("parts=%d sentPhotos=%d", transport.smallParts.Load(), transport.sentPhotos.Load())
	}
}
