package tasks

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLedgerLoadRejectsAmbiguousHistoryWithoutChangingFile(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		kind string
	}{
		{name: "null", raw: `null`, kind: "null"},
		{name: "whitespace_null", raw: " \r\n\tnull\t\r\n", kind: "null"},
		{name: "duplicate_identical_ids", raw: `[{"id":"duplicate","status":"pending"},{"id":"duplicate","status":"pending"}]`, kind: "duplicate"},
		{name: "duplicate_overwrites_history", raw: `[{"id":"duplicate","status":"done","task":{"id":"duplicate","kind":"forward"}},{"id":"duplicate","status":"pending","task":{"id":"duplicate","kind":"forward"}}]`, kind: "duplicate"},
		{name: "conflicting_task_id", raw: `[{"id":"outer","task":{"id":"inner"}}]`, kind: "conflicting"},
		{name: "conflict_after_valid_record", raw: `[{"id":"valid","task":{"id":"valid"}},{"id":"outer","task":{"id":"inner"}}]`, kind: "conflicting"},
		{name: "nested_id_without_outer_id", raw: `[{"task":{"id":"inner"}}]`, kind: "conflicting"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger.json")
			original := []byte(test.raw)
			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
			for reopen := 0; reopen < 2; reopen++ {
				ledger, err := NewLedger(path)
				if err == nil || ledger != nil {
					t.Fatalf("reopen %d accepted ambiguous history: ledger=%v err=%v", reopen, ledger, err)
				}
				if !strings.Contains(err.Error(), test.kind) {
					t.Fatalf("reopen %d lost corruption reason %q: %v", reopen, test.kind, err)
				}
				actual, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(actual, original) {
					t.Fatalf("reopen %d modified the ledger instead of preserving it for repair", reopen)
				}
			}
		})
	}
}

func TestLedgerLoadKeepsSupportedEmptyAndLegacyFormats(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		ids  []string
	}{
		{name: "empty_array", raw: `[]`},
		{name: "structurally_empty_object", raw: `[{}]`},
		{name: "multiple_empty_objects", raw: `[{},{}]`},
		{name: "omitted_task_id", raw: `[{"id":"legacy","status":"pending"}]`, ids: []string{"legacy"}},
		{name: "empty_task_id", raw: `[{"id":"legacy","task":{"id":""}}]`, ids: []string{"legacy"}},
		{name: "matching_task_id", raw: `[{"id":"current","task":{"id":"current"}}]`, ids: []string{"current"}},
		{name: "empty_entries_with_history", raw: `[{},{"id":"first","task":{"id":"first"}},{},{"id":"second"},{}]`, ids: []string{"first", "second"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger.json")
			original := []byte(test.raw)
			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
			for reopen := 0; reopen < 2; reopen++ {
				ledger, err := NewLedger(path)
				if err != nil {
					t.Fatalf("reopen %d rejected compatible history: %v", reopen, err)
				}
				if got := len(ledger.Records()); got != len(test.ids) {
					t.Fatalf("reopen %d loaded %d records, want %d", reopen, got, len(test.ids))
				}
				for _, id := range test.ids {
					if record, ok := ledger.Get(id); !ok || record.ID != id {
						t.Fatalf("reopen %d lost record %q", reopen, id)
					}
				}
				actual, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(actual, original) {
					t.Fatalf("reopen %d rewrote the source ledger", reopen)
				}
			}
		})
	}
}

func TestLedgerLoadMissingFileRemainsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-created.json")
	for reopen := 0; reopen < 2; reopen++ {
		ledger, err := NewLedger(path)
		if err != nil {
			t.Fatalf("reopen %d rejected first start: %v", reopen, err)
		}
		if len(ledger.Records()) != 0 {
			t.Fatalf("reopen %d invented history", reopen)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("reopen %d created a ledger during read: %v", reopen, err)
		}
	}
}
