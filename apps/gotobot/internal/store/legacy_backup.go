package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gotobot/internal/media"
)

type LegacySnapshot struct {
	Directory string
	Sources   []LegacySource
}

// SnapshotLegacy copies the supplied regular files into a new private backup.
// A caller still must stop all writers before starting a migration: detecting
// changes to individual files cannot prove a cross-file-consistent snapshot.
func SnapshotLegacy(ctx context.Context, backupRoot string, sources []LegacySource) (LegacySnapshot, error) {
	if backupRoot == "" || len(sources) == 0 {
		return LegacySnapshot{}, errors.New("backup root and sources are required")
	}
	seen := map[LegacyKind]bool{}
	for _, source := range sources {
		if source.Kind != LegacyTaskLedger && source.Kind != LegacyArchive && source.Kind != LegacyReplayCache && source.Kind != LegacyReplayLedger && source.Kind != LegacyOpsAccounts && source.Kind != LegacyInstagramPoolManifest && source.Kind != LegacyInstagramPoolState && source.Kind != LegacyCollectorState && source.Kind != LegacyPlatformSession {
			return LegacySnapshot{}, errors.New("unsupported legacy source")
		}
		if seen[source.Kind] {
			return LegacySnapshot{}, errors.New("duplicate legacy source kind")
		}
		seen[source.Kind] = true
	}
	if err := os.MkdirAll(backupRoot, 0700); err != nil {
		return LegacySnapshot{}, err
	}
	info, err := os.Lstat(backupRoot)
	if err != nil {
		return LegacySnapshot{}, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return LegacySnapshot{}, errors.New("backup root must be a directory")
	}
	tmp, err := os.MkdirTemp(backupRoot, ".sqlite-migration-"+time.Now().UTC().Format("20060102-150405")+"-")
	if err != nil {
		return LegacySnapshot{}, err
	}
	defer os.RemoveAll(tmp)
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return LegacySnapshot{}, err
		}
		if err := copySnapshotFile(ctx, source.Path, filepath.Join(tmp, string(source.Kind)+".json")); err != nil {
			return LegacySnapshot{}, fmt.Errorf("backup %s: %w", source.Kind, err)
		}
	}
	final := filepath.Join(backupRoot, strings.TrimPrefix(filepath.Base(tmp), "."))
	if _, err := os.Lstat(final); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return LegacySnapshot{}, errors.New("backup destination already exists")
		}
		return LegacySnapshot{}, err
	}
	if err := os.Rename(tmp, final); err != nil {
		return LegacySnapshot{}, err
	}
	result := LegacySnapshot{Directory: final, Sources: make([]LegacySource, 0, len(sources))}
	for _, source := range sources {
		result.Sources = append(result.Sources, LegacySource{Kind: source.Kind, Path: filepath.Join(final, string(source.Kind)+".json")})
	}
	return result, nil
}

func copySnapshotFile(ctx context.Context, source, destination string) error {
	before, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !before.Mode().IsRegular() {
		return errors.New("source must be a regular file")
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	opened, err := in.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(before, opened) {
		return errors.New("source changed before copy")
	}
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, copyErr := media.CopyStream(ctx, io.MultiWriter(out, h), in)
	syncErr := out.Sync()
	closeErr := out.Close()
	if err := errors.Join(copyErr, syncErr, closeErr); err != nil {
		return err
	}
	after, err := in.Stat()
	if err != nil {
		return err
	}
	if after.Size() != opened.Size() || !after.ModTime().Equal(opened.ModTime()) {
		return errors.New("source changed during copy")
	}
	digest, err := hashLegacySource(ctx, source)
	if err != nil {
		return err
	}
	if digest != hex.EncodeToString(h.Sum(nil)) {
		return errors.New("backup verification failed")
	}
	finalInfo, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !finalInfo.Mode().IsRegular() || !os.SameFile(opened, finalInfo) {
		return errors.New("source replaced during copy")
	}
	backupDigest, err := hashLegacySource(ctx, destination)
	if err != nil {
		return err
	}
	if backupDigest != digest {
		return errors.New("backup readback verification failed")
	}
	return nil
}
