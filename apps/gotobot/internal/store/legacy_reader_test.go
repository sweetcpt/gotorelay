package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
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
