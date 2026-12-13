package telegram

import (
	"context"
	"errors"
	"fmt"
	"github.com/gotd/td/tg"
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
