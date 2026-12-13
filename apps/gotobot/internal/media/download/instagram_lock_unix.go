//go:build !windows

package download

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	"gotobot/internal/store"
)

// Lock the exact first-byte lockfile used by Python instagram_pool._locked.
// Keeping the file is intentional: unlinking permits two unrelated inodes.
func lockInstagramLegacyPool(ctx context.Context, stateFile string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(stateFile) {
		return nil, errors.New("Instagram state path must be absolute")
	}
	path := filepath.Clean(stateFile) + ".pool-lock"
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, errors.New("Instagram pool lock unavailable")
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, store.ErrPlatformSessionBusy
	}
	if err = ctx.Err(); err != nil {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		_ = f.Close()
		return nil, err
	}
	return func() { _ = unix.Flock(int(f.Fd()), unix.LOCK_UN); _ = f.Close() }, nil
}
