package media

import (
	"encoding/json"
	"errors"
	"io"
)

// NewRecordDecoder bounds the unread bytes of a single JSON value or key.
// The input may be much larger than the limit. InputOffset accounts for bytes
// already consumed, including data read ahead by encoding/json.
func NewRecordDecoder(src io.Reader) *json.Decoder {
	return newRecordDecoder(src, MaxMetadataFileBytes)
}

type recordReader struct {
	src          io.Reader
	decoder      *json.Decoder
	total, limit int64
}

func newRecordDecoder(src io.Reader, limit int64) *json.Decoder {
	r := &recordReader{src: src, limit: limit}
	r.decoder = json.NewDecoder(r)
	return r.decoder
}

func (r *recordReader) Read(p []byte) (int, error) {
	remaining := r.limit - (r.total - r.decoder.InputOffset())
	if remaining <= 0 {
		return 0, ErrFileTooLarge
	}
	if int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := r.src.Read(p)
	r.total += int64(n)
	return n, err
}

// WalkJSONArray decodes one array element at a time and rejects trailing data.
func WalkJSONArray[T any](reader io.Reader, visit func(int, T) error) error {
	decoder := NewRecordDecoder(reader)
	start, err := decoder.Token()
	if err != nil {
		return err
	}
	if start != json.Delim('[') {
		return errors.New("expected a JSON array (JSON null is invalid)")
	}
	for index := 0; decoder.More(); index++ {
		var value T
		if err := decoder.Decode(&value); err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if err := visit(index, value); err != nil {
			return err
		}
	}
	if _, err := decoder.Token(); err != nil {
		if errors.Is(err, io.EOF) {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	return requireJSONEnd(decoder)
}

// ReadJSONObject decodes one keyed value at a time without buffering the document.
func ReadJSONObject[T any](reader io.Reader) (map[string]T, error) {
	decoder := NewRecordDecoder(reader)
	start, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if start == nil {
		return nil, requireJSONEnd(decoder)
	}
	if start != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	values := make(map[string]T)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		var value T
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		values[token.(string)] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	return values, requireJSONEnd(decoder)
}

func requireJSONEnd(decoder *json.Decoder) error {
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after JSON document")
	}
	return nil
}
