package media

import (
	"encoding/json"
	"errors"
	"io"
)

// WalkJSONArray decodes one array element at a time and rejects trailing data.
func WalkJSONArray[T any](reader io.Reader, visit func(int, T) error) error {
	decoder := json.NewDecoder(reader)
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
	decoder := json.NewDecoder(reader)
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
