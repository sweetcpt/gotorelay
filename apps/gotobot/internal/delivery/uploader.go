package delivery

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"gotobot/internal/scheduler/tasks"
)

var safeAccountID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)

// CredentialResolver resolves an AccountStore SecretRef or a legacy account
// directory entry into a CLI-readable file. cleanup must be called after use.
type CredentialResolver interface {
	ResolveCredential(context.Context, string, string, string) (string, func(), error)
}

func resolveCredential(ctx context.Context, resolver CredentialResolver, root, accountID, suffix string) (string, func(), error) {
	if resolver == nil {
		path, err := CredentialFile(root, accountID, suffix)
		return path, func() {}, err
	}
	path, cleanup, err := resolver.ResolveCredential(ctx, accountID, root, suffix)
	if cleanup == nil {
		cleanup = func() {}
	}
	return path, cleanup, err
}

type Request struct {
	SourceSite     string
	Platform       tasks.Platform
	AccountID      string
	Files          []string
	Title          string
	Description    string
	Tags           []string
	SourceURL      string
	RemoteDir      string
	Partition      int
	SeasonID       string
	Copyright      int
	DelaySeconds   int
	BilibiliLine   string
	BilibiliSubmit string
	CoverPath      string
	Dynamic        string
	NoReprint      bool
	UploadLimit    int
}

type Result struct {
	ExternalID        string
	ExternalURL       string
	RemotePaths       []string // per-file remote paths, persisted for read-only reconciliation
	RemoteState       string
	OpenListWebURL    string                   // public browser entry (file or directory)
	OpenListFiles     []tasks.OpenListFileLink // per-file signed /d/ deep links
	ReceiptVerifiedAt time.Time
	CollectionStatus  string
	CollectionError   string
}

type Uploader interface {
	Upload(context.Context, Request) (Result, error)
}

type Registry struct {
	mu        sync.RWMutex
	uploaders map[tasks.Platform]Uploader
}

func NewRegistry() *Registry { return &Registry{uploaders: make(map[tasks.Platform]Uploader)} }

func (r *Registry) Register(platform tasks.Platform, uploader Uploader) {
	if r == nil || uploader == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.uploaders[platform] = uploader
}

func (r *Registry) Get(platform tasks.Platform) Uploader {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.uploaders[platform]
}

func (r *Registry) Upload(ctx context.Context, request Request) (Result, error) {
	if r == nil {
		return Result{}, fmt.Errorf("upload registry is not configured")
	}
	r.mu.RLock()
	uploader := r.uploaders[request.Platform]
	r.mu.RUnlock()
	if uploader == nil {
		return Result{}, fmt.Errorf("no uploader registered for %s", request.Platform)
	}
	return uploader.Upload(ctx, request)
}

func ValidateRegularFiles(paths []string) ([]string, error) {
	files := make([]string, 0, len(paths))
	for _, raw := range paths {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		resolved, err := filepath.EvalSymlinks(raw)
		if err != nil {
			return nil, fmt.Errorf("resolve media file %q: %w", raw, err)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return nil, fmt.Errorf("stat media file %q: %w", raw, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("media is not a regular file: %s", raw)
		}
		files = append(files, resolved)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no uploadable media file")
	}
	return files, nil
}

func CredentialFile(root, accountID, suffix string) (string, error) {
	if !safeAccountID.MatchString(accountID) {
		return "", fmt.Errorf("invalid account id")
	}
	rootResolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve credential root: %w", err)
	}
	candidate := filepath.Join(rootResolved, accountID+suffix)
	linfo, err := os.Lstat(candidate)
	if err != nil {
		return "", fmt.Errorf("credential file not found")
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("credential file must not be symlink")
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve credential file: %w", err)
	}
	rel, err := filepath.Rel(rootResolved, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("credential escaped credential root")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("credential file is not regular")
	}
	return resolved, nil
}
