// Package credentials resolves opaque SecretRef values at runtime without
// placing secret material in task payloads, AccountStore API responses, logs,
// or Redis. The shape follows the env/file/exec-style SecretRef pattern used by
// mature self-hosted systems; SOPS remains an optional external provider.
package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/media/processrun"
)

const defaultMaxBytes int64 = 1024 * 1024

var (
	envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	idPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)
)

type Provider string

const (
	ProviderEnv    Provider = "env"
	ProviderFile   Provider = "file"
	ProviderCookie Provider = "cookie"
	ProviderSOPS   Provider = "sops"
)

// Reference is a parsed secret reference. Value never contains the resolved
// secret; for SOPS it contains only a file path and optional JSON pointer.
type Reference struct {
	Provider Provider
	Value    string
	Pointer  string
}

func Parse(raw string) (Reference, error) {
	raw = strings.TrimSpace(raw)
	providerText, value, ok := strings.Cut(raw, ":")
	if !ok || strings.TrimSpace(value) == "" {
		return Reference{}, errors.New("credential reference must use env:, file:, cookie:, or sops:")
	}
	ref := Reference{Provider: Provider(strings.ToLower(strings.TrimSpace(providerText))), Value: strings.TrimSpace(value)}
	if ref.Provider == ProviderSOPS {
		if path, pointer, found := strings.Cut(ref.Value, "#"); found {
			ref.Value = strings.TrimSpace(path)
			ref.Pointer = strings.TrimSpace(pointer)
			if ref.Pointer != "" && !strings.HasPrefix(ref.Pointer, "/") {
				return Reference{}, errors.New("sops JSON pointer must start with '/'")
			}
		}
	}
	switch ref.Provider {
	case ProviderEnv:
		if !envNamePattern.MatchString(ref.Value) {
			return Reference{}, errors.New("invalid environment variable name")
		}
	case ProviderCookie:
		if !idPattern.MatchString(ref.Value) {
			return Reference{}, errors.New("invalid cookie credential id")
		}
	case ProviderFile, ProviderSOPS:
		if !filepath.IsAbs(ref.Value) {
			return Reference{}, errors.New("credential file path must be absolute")
		}
	default:
		return Reference{}, fmt.Errorf("unsupported credential provider %q", ref.Provider)
	}
	return ref, nil
}

type Config struct {
	CredentialDir string
	AllowedRoots  []string
	SOPSPath      string
	TempDir       string
	Timeout       time.Duration
	MaxBytes      int64
}

type Resolver struct {
	cfg Config
}

func New(config Config) (*Resolver, error) {
	if config.MaxBytes <= 0 {
		config.MaxBytes = defaultMaxBytes
	}
	if config.Timeout <= 0 {
		config.Timeout = 30 * time.Second
	}
	if strings.TrimSpace(config.SOPSPath) == "" {
		config.SOPSPath = "sops"
	}
	config.CredentialDir = strings.TrimSpace(config.CredentialDir)
	roots := append([]string(nil), config.AllowedRoots...)
	if config.CredentialDir != "" {
		roots = append(roots, config.CredentialDir)
	}
	config.AllowedRoots = nil
	seen := map[string]struct{}{}
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		absolute, err := filepath.Abs(root)
		if err != nil {
			return nil, fmt.Errorf("resolve credential root: %w", err)
		}
		absolute = filepath.Clean(absolute)
		if _, ok := seen[absolute]; ok {
			continue
		}
		seen[absolute] = struct{}{}
		config.AllowedRoots = append(config.AllowedRoots, absolute)
	}
	return &Resolver{cfg: config}, nil
}

func (r *Resolver) Resolve(ctx context.Context, raw string) ([]byte, error) {
	if r == nil {
		return nil, errors.New("credential resolver is not configured")
	}
	ref, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	switch ref.Provider {
	case ProviderEnv:
		value, ok := os.LookupEnv(ref.Value)
		if !ok || value == "" {
			return nil, fmt.Errorf("credential environment variable %q is not set", ref.Value)
		}
		return r.bounded([]byte(value))
	case ProviderCookie:
		if r.cfg.CredentialDir == "" {
			return nil, errors.New("cookie credential directory is not configured")
		}
		return r.readFile(filepath.Join(r.cfg.CredentialDir, ref.Value+".cookie.json"))
	case ProviderFile:
		return r.readFile(ref.Value)
	case ProviderSOPS:
		return r.resolveSOPS(ctx, ref)
	default:
		return nil, errors.New("unsupported credential provider")
	}
}

// Materialize returns a filesystem path suitable for a CLI. Existing file and
// cookie providers are returned directly after validation. Env and SOPS values
// are written to a private temporary file and removed by cleanup.
func (r *Resolver) Materialize(ctx context.Context, raw, suffix string) (path string, cleanup func(), err error) {
	if r == nil {
		return "", nil, errors.New("credential resolver is not configured")
	}
	ref, err := Parse(raw)
	if err != nil {
		return "", nil, err
	}
	switch ref.Provider {
	case ProviderFile:
		path, err = r.validateFile(ref.Value)
		return path, func() {}, err
	case ProviderCookie:
		if r.cfg.CredentialDir == "" {
			return "", nil, errors.New("cookie credential directory is not configured")
		}
		path, err = r.validateFile(filepath.Join(r.cfg.CredentialDir, ref.Value+".cookie.json"))
		return path, func() {}, err
	}
	value, err := r.Resolve(ctx, raw)
	if err != nil {
		return "", nil, err
	}
	if suffix == "" {
		suffix = ".secret"
	}
	file, err := os.CreateTemp(r.cfg.TempDir, "tgbot-credential-*"+suffix)
	if err != nil {
		return "", nil, fmt.Errorf("create credential temp file: %w", err)
	}
	path = file.Name()
	remove := func() { _ = os.Remove(path) }
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		remove()
		return "", nil, fmt.Errorf("protect credential temp file: %w", err)
	}
	if _, err := file.Write(value); err != nil {
		_ = file.Close()
		remove()
		return "", nil, fmt.Errorf("write credential temp file: %w", err)
	}
	if err := file.Close(); err != nil {
		remove()
		return "", nil, fmt.Errorf("close credential temp file: %w", err)
	}
	return path, remove, nil
}

func (r *Resolver) readFile(path string) ([]byte, error) {
	resolved, err := r.validateFile(path)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(resolved)
	if err != nil {
		return nil, fmt.Errorf("open credential file: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat credential file: %w", err)
	}
	if info.Size() > r.cfg.MaxBytes {
		return nil, errors.New("credential exceeds maximum size")
	}
	data, err := io.ReadAll(io.LimitReader(file, r.cfg.MaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read credential file: %w", err)
	}
	return r.bounded(data)
}

func (r *Resolver) validateFile(path string) (string, error) {
	path = strings.TrimSpace(path)
	if !filepath.IsAbs(path) {
		return "", errors.New("credential file path must be absolute")
	}
	clean := filepath.Clean(path)
	linfo, err := os.Lstat(clean)
	if err != nil {
		return "", errors.New("credential file is unavailable")
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("credential file must not be a symlink")
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", errors.New("credential file is unavailable")
	}
	if len(r.cfg.AllowedRoots) > 0 && !withinAnyRoot(resolved, r.cfg.AllowedRoots) {
		return "", errors.New("credential file is outside allowed roots")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("credential file must be a regular file")
	}
	if info.Size() > r.cfg.MaxBytes {
		return "", errors.New("credential exceeds maximum size")
	}
	return resolved, nil
}

func withinAnyRoot(path string, roots []string) bool {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	absolute = filepath.Clean(absolute)
	for _, root := range roots {
		rootAbsolute, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		rootResolved, err := filepath.EvalSymlinks(rootAbsolute)
		if err != nil {
			continue
		}
		// Canonicalize both sides before the containment check. On Windows an
		// allowed root may arrive as an 8.3 short path while EvalSymlinks on the
		// existing credential file returns its long path.
		rel, err := filepath.Rel(filepath.Clean(rootResolved), absolute)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			return true
		}
	}
	return false
}

func (r *Resolver) resolveSOPS(ctx context.Context, ref Reference) ([]byte, error) {
	if _, err := r.validateFile(ref.Value); err != nil {
		return nil, err
	}
	commandCtx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	max := int(r.cfg.MaxBytes)
	result, err := processrun.RunWithOptions(commandCtx, processrun.Options{
		MaxStdoutBytes: max,
		MaxStderrBytes: 32 * 1024,
	}, r.cfg.SOPSPath, "--decrypt", "--output-type", "json", ref.Value)
	if err != nil {
		return nil, fmt.Errorf("decrypt credential with sops: %w", err)
	}
	if int64(len(result.Stdout)) >= r.cfg.MaxBytes {
		return nil, errors.New("decrypted credential exceeds maximum size")
	}
	data := []byte(result.Stdout)
	if ref.Pointer == "" {
		return r.bounded(data)
	}
	var document any
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, errors.New("decrypted credential is not valid JSON")
	}
	value, err := jsonPointer(document, ref.Pointer)
	if err != nil {
		return nil, err
	}
	if text, ok := value.(string); ok {
		return r.bounded([]byte(text))
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, errors.New("encode selected credential value")
	}
	return r.bounded(encoded)
}

func jsonPointer(document any, pointer string) (any, error) {
	if pointer == "" {
		return document, nil
	}
	current := document
	for _, raw := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		token := strings.ReplaceAll(strings.ReplaceAll(raw, "~1", "/"), "~0", "~")
		switch node := current.(type) {
		case map[string]any:
			value, found := node[token]
			if !found {
				return nil, errors.New("sops JSON pointer was not found")
			}
			current = value
		case []any:
			index, err := strconv.Atoi(token)
			if err != nil || index < 0 || index >= len(node) {
				return nil, errors.New("sops JSON pointer array index is invalid")
			}
			current = node[index]
		default:
			return nil, errors.New("sops JSON pointer traverses a scalar value")
		}
	}
	return current, nil
}

func (r *Resolver) bounded(value []byte) ([]byte, error) {
	if int64(len(value)) > r.cfg.MaxBytes {
		return nil, errors.New("credential exceeds maximum size")
	}
	return append([]byte(nil), value...), nil
}

// ReferenceStore is implemented by AccountStore without exposing references in
// its public Accounts response.
type ReferenceStore interface {
	CredentialReference(accountID string) (string, bool)
}

// AccountMaterializer resolves AccountStore refs and falls back to the legacy
// account directory when no ref has been assigned yet.
type AccountMaterializer struct {
	Store    ReferenceStore
	Resolver *Resolver
}

func (m AccountMaterializer) ResolveCredential(ctx context.Context, accountID, fallbackRoot, suffix string) (string, func(), error) {
	if m.Resolver == nil {
		return "", nil, errors.New("credential resolver is not configured")
	}
	if m.Store != nil {
		if ref, ok := m.Store.CredentialReference(accountID); ok && strings.TrimSpace(ref) != "" {
			ref = strings.TrimSpace(ref)
			// AccountStore's cookie import stores raw cookie JSON. The existing
			// biliup adapter expects a complete YAML upload configuration and
			// must never pass cookie JSON to --config. Until the pinned biliup
			// binary is explicitly adapted to its cookie-file flag, preserve the
			// known-good legacy YAML for .yaml consumers.
			if !(strings.EqualFold(suffix, ".yaml") && strings.HasPrefix(strings.ToLower(ref), string(ProviderCookie)+":")) {
				return m.Resolver.Materialize(ctx, ref, suffix)
			}
		}
	}
	if !idPattern.MatchString(accountID) {
		return "", nil, errors.New("invalid account id")
	}
	candidate, err := filepath.Abs(filepath.Join(fallbackRoot, accountID+suffix))
	if err != nil {
		return "", nil, errors.New("resolve legacy credential path")
	}
	return m.Resolver.Materialize(ctx, "file:"+candidate, suffix)
}
