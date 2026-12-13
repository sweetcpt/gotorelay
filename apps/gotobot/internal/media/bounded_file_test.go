package media

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReadBoundedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(path, []byte("1234"), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := ReadBoundedFile(path, 4)
	if err != nil || string(data) != "1234" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	if _, err = ReadBoundedFile(path, 3); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("oversize err=%v", err)
	}
}
