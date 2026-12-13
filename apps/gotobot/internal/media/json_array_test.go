package media

import (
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
