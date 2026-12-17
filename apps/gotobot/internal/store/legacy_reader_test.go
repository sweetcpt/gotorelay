package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gotobot/internal/media"
)

func TestReadLegacyRecordsStreamsArrayAndObject(t *testing.T) {
	for _, tc := range []struct {
		kind LegacyKind
		body string
		keys []string
	}{
		{LegacyTaskLedger, `[{"id":"a","status":"uncertain"},{"id":"b","unknown":{"preserve":true}}]`, []string{"a", "b"}},
		{LegacyArchive, `{"s:a:1":{"status":"legacy_seen"},"s:a:2":{"status":"baseline"}}`, []string{"s:a:1", "s:a:2"}},
		{LegacyReplayCache, `{"room:1":{"text":"post"}}`, []string{"room:1"}},
		{LegacyCollectorState, `{"youtube:a":{"source_key":"youtube:a","baseline_ready":true}}`, []string{"youtube:a"}},
	} {
		path := filepath.Join(t.TempDir(), "source.json")
		if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		var keys []string
		err := ReadLegacyRecords(path, tc.kind, func(key string, value json.RawMessage) error {
			if !json.Valid(value) {
				t.Fatal("invalid record")
			}
			keys = append(keys, key)
			return nil
		})
		if err != nil || !reflect.DeepEqual(keys, tc.keys) {
			t.Fatalf("%s keys=%v err=%v", tc.kind, keys, err)
		}
	}
}

func TestReadLegacyRecordsRejectsNullTruncationAndMissingIDs(t *testing.T) {
	for _, tc := range []struct {
		kind LegacyKind
		body string
	}{
		{LegacyTaskLedger, `null`}, {LegacyArchive, `null`}, {LegacyReplayCache, `[]`}, {LegacyCollectorState, `[]`},
		{LegacyTaskLedger, `[{"id":"a"}`}, {LegacyTaskLedger, `[{"status":"done"}]`},
		{LegacyArchive, `{"key":null}`}, {LegacyArchive, `{} {}`},
	} {
		path := filepath.Join(t.TempDir(), "source.json")
		if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := ReadLegacyRecords(path, tc.kind, func(string, json.RawMessage) error { return nil }); err == nil {
			t.Errorf("accepted %s %s", tc.kind, tc.body)
		}
	}
}

func TestLegacyReaderRejectsLargeRecordNotLargeLedger(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ledger.json")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	block := strings.Repeat("a", 64<<10)
	const count = media.MaxMetadataFileBytes/(64<<10) + 1
	for i := 0; i < count; i++ {
		sep := ","
		if i == 0 {
			sep = "["
		}
		if _, err = f.WriteString(sep + `{"id":"fixture","text":"` + block + `"}`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = f.WriteString("]"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	seen := 0
	visit := func(string, json.RawMessage) error { seen++; return nil }
	if err = ReadLegacyRecords(p, LegacyTaskLedger, visit); err != nil || seen != count {
		t.Fatalf("records=%d err=%v", seen, err)
	}
	// One large, unterminated string must stop at the budget before reaching EOF.
	if err = os.WriteFile(p, []byte(`[{"id":"`), 0600); err != nil {
		t.Fatal(err)
	}
	f, err = os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for range count {
		if _, err = f.WriteString(block); err != nil {
			t.Fatal(err)
		}
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if err = ReadLegacyRecords(p, LegacyTaskLedger, visit); !errors.Is(err, media.ErrFileTooLarge) || seen != count {
		t.Fatalf("records=%d err=%v", seen, err)
	}
}
