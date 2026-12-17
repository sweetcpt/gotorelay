package media

import (
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestWalkJSONArrayRejectsInvalidDocuments(t *testing.T) {
	for _, data := range []string{"null", "{}", "[1,", "[1] []", "[1] garbage"} {
		if err := WalkJSONArray(strings.NewReader(data), func(_ int, _ int) error { return nil }); err == nil {
			t.Errorf("accepted invalid array document %q", data)
		}
	}

	var seen []int
	if err := WalkJSONArray(strings.NewReader("[2,4]"), func(index, value int) error {
		seen = append(seen, index, value)
		return nil
	}); err != nil || !reflect.DeepEqual(seen, []int{0, 2, 1, 4}) {
		t.Fatalf("got %v, error %v", seen, err)
	}
}

func TestRecordDecoderTracksReadAheadAndOversizedTail(t *testing.T) {
	const limit = 64
	prefix := "[" + strings.Repeat(`{"id":"a"},`, 1000)
	src := strings.NewReader(prefix + `{"x":"` + strings.Repeat("x", 1<<20) + `"}]`)
	d := newRecordDecoder(src, limit)
	if _, err := d.Token(); err != nil {
		t.Fatal(err)
	}
	var raw json.RawMessage
	for i := 0; i < 1000; i++ {
		if !d.More() {
			t.Fatalf("stream stopped at %d", i)
		}
		if err := d.Decode(&raw); err != nil {
			t.Fatal(i, err)
		}
	}
	if err := d.Decode(&raw); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("large row: %v", err)
	}
	if src.Len() < (1<<20)-limit {
		t.Fatal("read past row budget")
	}
	for _, input := range []string{`{"` + strings.Repeat("k", limit*2) + `":1}`, `[] "` + strings.Repeat("v", limit*2) + `"`} {
		d = newRecordDecoder(strings.NewReader(input), limit)
		for {
			_, err := d.Token()
			if errors.Is(err, ErrFileTooLarge) {
				break
			}
			if err != nil {
				t.Fatalf("oversize token: %v", err)
			}
		}
	}
	d = newRecordDecoder(strings.NewReader("[1,2]"), limit)
	for i := 0; i < 4; i++ {
		if _, err := d.Token(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Token(); err != io.EOF {
		t.Fatal(err)
	}
}
