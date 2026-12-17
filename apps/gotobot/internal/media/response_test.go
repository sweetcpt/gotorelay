package media

import (
	"errors"
	"strings"
	"testing"
)

func TestDecodeAPIResponseRequiresEntireBody(t *testing.T) {
	const doc = `{"id":"receipt"}`
	full := doc + strings.Repeat(" ", (1<<20)-len(doc))
	var out struct{ ID string }
	if err := DecodeAPIResponse(strings.NewReader(full), &out); err != nil || out.ID != "receipt" {
		t.Fatalf("at limit: %v", err)
	}
	input := strings.NewReader(full + " extra")
	if err := DecodeAPIResponse(input, &out); !errors.Is(err, ErrResponseTooLarge) || input.Len() != 5 {
		t.Fatalf("extra bytes %d: %v", input.Len(), err)
	}
	for _, bad := range []string{doc + doc, doc + "!", doc[:len(doc)-1]} {
		if DecodeAPIResponse(strings.NewReader(bad), &out) == nil {
			t.Fatal("accepted invalid response")
		}
	}
}
