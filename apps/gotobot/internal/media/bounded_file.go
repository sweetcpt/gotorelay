package media

import (
	"errors"
	"io"
	"math"
	"os"
)

// MaxMetadataFileBytes bounds local configuration and credential documents.
const MaxMetadataFileBytes = 16 << 20

var ErrFileTooLarge = errors.New("file exceeds size limit")

// ReadBoundedFile limits formats that must be decoded from a byte slice.
func ReadBoundedFile(path string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 || maxBytes == math.MaxInt64 {
		return nil, errors.New("invalid file size limit")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, ErrFileTooLarge
	}
	return data, nil
}
