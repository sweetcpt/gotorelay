//go:build windows

package credentials

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func shortPathForTest(t *testing.T, path string) string {
	t.Helper()
	longPath, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	buffer := make([]uint16, 32768)
	n, err := windows.GetShortPathName(longPath, &buffer[0], uint32(len(buffer)))
	if err != nil || n == 0 || int(n) >= len(buffer) {
		t.Skipf("Windows short path alias is unavailable: %v", err)
	}
	return windows.UTF16ToString(buffer[:n])
}

func TestResolverAllowsFileUnderShortPathAllowedRoot(t *testing.T) {
	root := t.TempDir()
	shortRoot := shortPathForTest(t, root)
	if strings.EqualFold(filepath.Clean(shortRoot), filepath.Clean(root)) {
		t.Skip("volume does not provide an 8.3 alias for this temporary root")
	}
	file := filepath.Join(root, "credential.json")
	if err := os.WriteFile(file, []byte("synthetic credential fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	resolver, err := New(Config{AllowedRoots: []string{shortRoot}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := resolver.validateFile(file); err != nil {
		t.Fatalf("file beneath an allowed short-path root was rejected: %v", err)
	}
}
