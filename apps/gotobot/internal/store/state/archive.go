package state

import (
	"fmt"
	"os"
	"sync"
)

type Archive struct {
	path string
	mu   sync.Mutex
}

func NewArchive(path string) *Archive {
	return &Archive{path: path}
}

func (a *Archive) Path() string {
	return a.path
}

func (a *Archive) Append(key string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	f, err := os.OpenFile(a.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintln(f, key)
	return err
}
