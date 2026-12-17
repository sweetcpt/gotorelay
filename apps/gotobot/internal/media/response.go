package media

import (
	"encoding/json"
	"errors"
	"io"
)

var ErrResponseTooLarge = errors.New("response exceeds size limit")

// DecodeAPIResponse requires one complete JSON response. A valid prefix
// followed by additional data cannot serve as a delivery receipt.
func DecodeAPIResponse(body io.Reader, target any) error {
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if len(raw) > limit {
		return ErrResponseTooLarge
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, target)
}
