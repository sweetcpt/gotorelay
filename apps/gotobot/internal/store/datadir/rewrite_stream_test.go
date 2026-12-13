package datadir

import (
	"bytes"
	"strings"
	"testing"
)

func TestRewritePathStreamPreservesBoundariesAcrossReads(t *testing.T) {
	padding := strings.Repeat("x", (64<<10)-3)
	input := padding + "/oldest /old/media/item /old/file /old"
	want := padding + "/oldest /new/archive/item /new/file /new"
	var output bytes.Buffer
	variants := []rootVariant{
		{old: "/old/media", new: "/new/archive"},
		{old: "/old", new: "/new"},
	}
	n, err := rewritePathStream(&output, strings.NewReader(input), variants)
	if err != nil || n != 3 || output.String() != want {
		t.Fatalf("replacements=%d equal=%t error=%v", n, output.String() == want, err)
	}
}

func TestRewrittenJSONValidationRejectsTrailingOrTruncatedDocuments(t *testing.T) {
	for _, input := range []string{"[] {}", "{\"key\": [", "{\"key\" 0}", "[1,]"} {
		if validJSONDocument(strings.NewReader(input)) {
			t.Errorf("accepted invalid JSON %q", input)
		}
	}
	if !validJSONDocument(strings.NewReader("{\"key\":[1,2],\"other\":null}")) {
		t.Fatal("valid JSON rejected")
	}
}
