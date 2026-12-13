//go:build windows

package download

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
	"gotobot/internal/store"
)

func lockInstagramLegacyPool(ctx context.Context, stateFile string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(stateFile) {
		return nil, errors.New("Instagram state path must be absolute")
	}
	f, err := os.OpenFile(filepath.Clean(stateFile)+".pool-lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, errors.New("Instagram pool lock unavailable")
	}
	var overlapped windows.Overlapped
	err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
	if err != nil {
		_ = f.Close()
		return nil, store.ErrPlatformSessionBusy
	}
	if err = ctx.Err(); err != nil {
		_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &overlapped)
		_ = f.Close()
		return nil, err
	}
	return func() { _ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &overlapped); _ = f.Close() }, nil
}
