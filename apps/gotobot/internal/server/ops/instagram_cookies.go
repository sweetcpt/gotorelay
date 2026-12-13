package ops

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const maximumInstagramCookieBytes = 4 * 1024 * 1024

// InstagramCookieSlot is the redacted WebUI representation of one rotating
// gallery-dl cookie file. It intentionally contains no cookie values.
type InstagramCookieSlot struct {
	ID        string    `json:"id"`
	FileName  string    `json:"file_name"`
	SizeBytes int64     `json:"size_bytes"`
	UpdatedAt time.Time `json:"updated_at"`
}

// InstagramCookieStore owns only the site-specific cookie directory used by
// the Instagram gallery-dl downloader. Uploads replace one exact slot through
// a temporary file and never write cookie content to metadata or logs.
type InstagramCookieStore struct {
	dir string
	mu  sync.Mutex
}

func NewInstagramCookieStore(dir string) (*InstagramCookieStore, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, fmt.Errorf("Instagram cookie directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create Instagram cookie directory: %w", err)
	}
	return &InstagramCookieStore{dir: filepath.Clean(dir)}, nil
}

func (s *InstagramCookieStore) List() ([]InstagramCookieSlot, error) {
	if s == nil {
		return nil, fmt.Errorf("Instagram cookie store is unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("read Instagram cookie directory: %w", err)
	}
	slots := make([]InstagramCookieSlot, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".cookies") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, fmt.Errorf("stat Instagram cookie file: %w", err)
		}
		slots = append(slots, InstagramCookieSlot{
			ID:        strings.TrimSuffix(entry.Name(), ".cookies"),
			FileName:  entry.Name(),
			SizeBytes: info.Size(),
			UpdatedAt: info.ModTime().UTC(),
		})
	}
	sort.Slice(slots, func(i, j int) bool { return slots[i].ID < slots[j].ID })
	return slots, nil
}

func (s *InstagramCookieStore) Upload(slotID string, raw []byte) (InstagramCookieSlot, error) {
	if s == nil {
		return InstagramCookieSlot{}, fmt.Errorf("Instagram cookie store is unavailable")
	}
	slotID = strings.TrimSpace(slotID)
	if !safeInstagramCookieSlotID(slotID) {
		return InstagramCookieSlot{}, fmt.Errorf("invalid Instagram cookie slot")
	}
	if err := validateInstagramNetscapeCookie(raw); err != nil {
		return InstagramCookieSlot{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return InstagramCookieSlot{}, fmt.Errorf("create Instagram cookie directory: %w", err)
	}
	tmp, err := os.CreateTemp(s.dir, ".instagram-cookie-*.tmp")
	if err != nil {
		return InstagramCookieSlot{}, fmt.Errorf("create temporary Instagram cookie: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return InstagramCookieSlot{}, fmt.Errorf("restrict temporary Instagram cookie: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return InstagramCookieSlot{}, fmt.Errorf("write Instagram cookie: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return InstagramCookieSlot{}, fmt.Errorf("sync Instagram cookie: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return InstagramCookieSlot{}, fmt.Errorf("close Instagram cookie: %w", err)
	}
	target := filepath.Join(s.dir, slotID+".cookies")
	if err := replaceCookieFile(tmpPath, target); err != nil {
		return InstagramCookieSlot{}, fmt.Errorf("replace Instagram cookie: %w", err)
	}
	info, err := os.Stat(target)
	if err != nil {
		return InstagramCookieSlot{}, fmt.Errorf("stat replaced Instagram cookie: %w", err)
	}
	return InstagramCookieSlot{ID: slotID, FileName: filepath.Base(target), SizeBytes: info.Size(), UpdatedAt: info.ModTime().UTC()}, nil
}

func validateInstagramNetscapeCookie(raw []byte) error {
	if len(raw) == 0 || len(raw) > maximumInstagramCookieBytes {
		return fmt.Errorf("Instagram cookie file is empty or too large")
	}
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	scanner.Buffer(make([]byte, 4096), maximumInstagramCookieBytes)
	seenCookie := false
	instagramDomain := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "#HttpOnly_") {
			continue
		}
		fields := strings.Split(scanner.Text(), "\t")
		if len(fields) < 7 {
			return fmt.Errorf("Instagram cookie file is not Netscape format")
		}
		seenCookie = true
		domain := strings.ToLower(strings.TrimSpace(fields[0]))
		domain = strings.TrimPrefix(domain, "#httponly_")
		domain = strings.TrimPrefix(domain, ".")
		if domain == "instagram.com" || strings.HasSuffix(domain, ".instagram.com") {
			instagramDomain = true
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read Instagram cookie file: %w", err)
	}
	if !seenCookie || !instagramDomain {
		return fmt.Errorf("Instagram cookie file contains no instagram.com cookie")
	}
	return nil
}

func safeInstagramCookieSlotID(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func replaceCookieFile(tmpPath, target string) error {
	if err := os.Rename(tmpPath, target); err == nil {
		return nil
	}
	// Windows cannot rename over an existing file. The target is an exact
	// validated slot path, so remove only that file before the fallback move.
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Rename(tmpPath, target)
}

