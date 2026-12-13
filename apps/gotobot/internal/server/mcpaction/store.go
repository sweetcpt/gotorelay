package mcpaction

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

const maxStoreBytes = 8 << 20
const maxOperations = 2000

type diskState struct {
	Version  int              `json:"version"`
	Owner    string           `json:"owner"`
	Node     string           `json:"node"`
	Identity string           `json:"identity"`
	Records  map[string]entry `json:"records"`
}
type signedStore struct {
	Data json.RawMessage `json:"data"`
	MAC  string          `json:"mac"`
}

// Lock is an actual OS lock, not a sentinel whose stale existence requires
// unsafe deletion after a crash. A second process fails closed.
func openStoreLock(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	if dir, e := os.Lstat(filepath.Dir(path)); e != nil || !dir.IsDir() || dir.Mode()&os.ModeSymlink != 0 {
		return nil, ErrUnavailable
	}
	if e := os.Chmod(filepath.Dir(path), 0700); e != nil {
		return nil, e
	}
	if i, e := os.Lstat(path); e == nil && !i.Mode().IsRegular() {
		return nil, ErrUnavailable
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = lockFile(f); e != nil {
		f.Close()
		return nil, ErrConflict
	}
	return f, nil
}
func loadStore(path string, key []byte, initial diskState) (diskState, error) {
	info, e := os.Lstat(path)
	if errors.Is(e, os.ErrNotExist) {
		return initial, nil
	}
	if e != nil || !info.Mode().IsRegular() || info.Size() > maxStoreBytes {
		return diskState{}, ErrUnavailable
	}
	f, e := os.Open(path)
	if e != nil {
		return diskState{}, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, maxStoreBytes+1))
	if e != nil || len(b) > maxStoreBytes {
		return diskState{}, ErrUnavailable
	}
	var env signedStore
	if json.Unmarshal(b, &env) != nil || !sameMAC(env.MAC, macHex(key, "operation-store", env.Data)) {
		return diskState{}, ErrUnavailable
	}
	var data diskState
	if json.Unmarshal(env.Data, &data) != nil || data.Version != initial.Version || data.Owner != initial.Owner || data.Node != initial.Node || data.Identity != initial.Identity || data.Records == nil || len(data.Records) > maxOperations {
		return diskState{}, ErrUnavailable
	}
	return data, nil
}
func saveStore(path string, key []byte, data diskState) error {
	b, e := json.Marshal(data)
	if e != nil {
		return e
	}
	envelope := signedStore{Data: b, MAC: macHex(key, "operation-store", json.RawMessage(b))}
	b, e = json.Marshal(envelope)
	if e != nil || len(b) > maxStoreBytes {
		return ErrUnavailable
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".mcp-operations-*")
	if e != nil {
		return e
	}
	name := f.Name()
	defer os.Remove(name)
	if _, e = f.Write(b); e != nil {
		f.Close()
		return e
	}
	if e = f.Chmod(0600); e != nil {
		f.Close()
		return e
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return durableReplace(name, path)
}
