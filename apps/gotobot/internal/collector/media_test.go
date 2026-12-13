package collectors

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMediaDownloaderAtomicallyPublishesCompleteResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("complete-media"))
	}))
	defer server.Close()

	destination := filepath.Join(t.TempDir(), "media", "item.bin")
	downloader := NewMediaDownloader(server.Client(), 1024)
	if err := downloader.Download(context.Background(), server.URL, destination); err != nil {
		t.Fatalf("Download: %v", err)
	}
	data, err := os.ReadFile(destination)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if got, want := string(data), "complete-media"; got != want {
		t.Fatalf("downloaded data = %q, want %q", got, want)
	}
}

func TestMediaDownloaderRejectsOversizedResponseWithoutFinalFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("too-large"))
	}))
	defer server.Close()

	destination := filepath.Join(t.TempDir(), "media", "item.bin")
	downloader := NewMediaDownloader(server.Client(), 4)
	if err := downloader.Download(context.Background(), server.URL, destination); err == nil {
		t.Fatal("Download unexpectedly accepted an oversized response")
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("final destination exists after failed download: %v", err)
	}
}

func TestMediaDownloaderRejectsSymlinkAncestor(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	link := filepath.Join(root, "linked")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("media"))
	}))
	defer server.Close()

	destination := filepath.Join(link, "item.bin")
	downloader := NewMediaDownloader(server.Client(), 1024)
	if err := downloader.Download(context.Background(), server.URL, destination); err == nil {
		t.Fatal("Download unexpectedly accepted a destination below a symlink ancestor")
	}
	if _, err := os.Stat(filepath.Join(outside, "item.bin")); !os.IsNotExist(err) {
		t.Fatalf("outside file exists after rejected download: %v", err)
	}
}
