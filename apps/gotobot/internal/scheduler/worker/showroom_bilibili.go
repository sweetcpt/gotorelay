package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"

	"gotobot/internal/scheduler/tasks"
)

func verifyDelegatedRecording(ctx context.Context, task tasks.Task, files []string) error {
	if len(files) != 1 || !tasks.ValidSourceSHA256(task.Source.ContentID) {
		return errors.New("invalid delegated recording identity")
	}
	f, err := os.Open(files[0])
	if err != nil {
		return errors.New("delegated recording unavailable")
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() <= 0 {
		return errors.New("delegated recording unavailable")
	}
	digest := sha256.New()
	buf := make([]byte, 256*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := f.Read(buf)
		_, _ = digest.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			return errors.New("delegated recording read failed")
		}
	}
	after, err := os.Stat(files[0])
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() ||
		!before.ModTime().Equal(after.ModTime()) || hex.EncodeToString(digest.Sum(nil)) != task.Source.ContentID {
		return errors.New("delegated recording identity changed")
	}
	return nil
}
