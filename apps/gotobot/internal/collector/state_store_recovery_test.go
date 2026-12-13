package collectors

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotobot/internal/store/state"
)

func TestStateStoreCorruptionRemainsBlockingAcrossRestart(t *testing.T) {
	for name, raw := range map[string]string{
		"truncated":        "{\"x:creator\":",
		"empty":            "",
		"null":             "null",
		"array":            "[]",
		"string":           "\"not a state object\"",
		"number":           "42",
		"boolean":          "false",
		"null_entry":       "{\"x:creator\":null}",
		"empty_entry":      "{\"x:creator\":{}}",
		"missing_identity": "{\"x:creator\":{\"cursor\":\"old\",\"baseline_ready\":true}}",
		"mismatched_key":   "{\"x:creator\":{\"source_key\":\"x:other\",\"baseline_ready\":true}}",
		"empty_key":        "{\"\":{\"source_key\":\"\"}}",
		"blank_key":        "{\" \":{\"source_key\":\" \"}}",
		"untrimmed_key":    "{\" x:creator \":{\"source_key\":\" x:creator \"}}",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "collector-state.json")
			original := []byte(raw)
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			for restart := 0; restart < 2; restart++ {
				store, err := NewStateStore(path)
				if err != nil {
					t.Fatal(err)
				}
				for attempt := 0; attempt < 2; attempt++ {
					assertCollectorStateRecoveryBlocked(t, store)
					got, err := os.ReadFile(path)
					if err != nil || !bytes.Equal(got, original) {
						t.Fatalf("damaged primary was moved or overwritten: %v", err)
					}
				}
			}
			matches, err := filepath.Glob(path + ".corrupt-*")
			if err != nil || len(matches) != 0 {
				t.Fatalf("corruption must remain at the primary path: %d markers, err=%v", len(matches), err)
			}
		})
	}
}

func TestStateStoreMissingPrimaryWithOldQuarantineRequiresRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "collector-state.json")
	quarantine := path + ".corrupt-123"
	if err := os.WriteFile(quarantine, []byte("unreadable legacy evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	for restart := 0; restart < 2; restart++ {
		store, err := NewStateStore(path)
		if err != nil {
			t.Fatal(err)
		}
		assertCollectorStateRecoveryBlocked(t, store)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("missing primary was recreated: %v", err)
		}
		if _, err := os.Stat(quarantine); err != nil {
			t.Fatalf("old recovery evidence was removed: %v", err)
		}
	}
}

func TestStateStoreAllowsGenuineFirstInitialization(t *testing.T) {
	for _, existingObject := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing", true: "empty_object"}[existingObject], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "new-directory", "collector-state.json")
			if existingObject {
				if err := state.AtomicWriteFile(path, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			store, err := NewStateStore(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, found, err := store.Load("x:creator"); err != nil || found {
				t.Fatalf("initial Load: found=%v err=%v", found, err)
			}
			if rows, err := store.List(); err != nil || len(rows) != 0 {
				t.Fatalf("initial List: %d rows err=%v", len(rows), err)
			}
			if err := store.Save(CollectorState{SourceKey: "x:creator", Cursor: "first", BaselineReady: true}); err != nil {
				t.Fatalf("initial Save: %v", err)
			}
		})
	}
}

func TestStateStoreRecoveryRequiresExplicitValidReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "collector-state.json")
	if err := os.WriteFile(path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := NewStateStore(path)
	if err != nil {
		t.Fatal(err)
	}
	assertCollectorStateRecoveryBlocked(t, store)
	want := CollectorState{SourceKey: "x:creator", Cursor: "verified-cursor", BaselineReady: true}
	restored, err := json.Marshal(map[string]CollectorState{want.SourceKey: want})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an operator restoring a verified backup, never an automatic reset.
	if err := state.AtomicWriteFile(path, restored, 0600); err != nil {
		t.Fatal(err)
	}
	for restart := 0; restart < 2; restart++ {
		got, found, err := store.Load(want.SourceKey)
		if err != nil || !found || got.Cursor != want.Cursor || !got.BaselineReady {
			t.Fatalf("restored cursor unavailable: found=%v baseline=%v err=%v", found, got.BaselineReady, err)
		}
		store, err = NewStateStore(path)
		if err != nil {
			t.Fatal(err)
		}
	}
}

type recoveryCountingCollector struct {
	calls int
}

func (c *recoveryCountingCollector) SourceKey() string { return "x:creator" }

func (c *recoveryCountingCollector) Fetch(context.Context, CollectorState) (FetchResult, error) {
	c.calls++
	return FetchResult{
		Cursor: "must-not-be-committed",
		Posts:  []CollectedPost{{Source: SourceIdentity{Platform: "x", Account: "creator", ContentID: "new-post"}}},
	}, nil
}

func TestRunnerNeverRebaselinesCorruptStateAfterRetryOrRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "collector-state.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	collector := &recoveryCountingCollector{}
	handler := &recordingHandler{}
	for restart := 0; restart < 2; restart++ {
		store, err := NewStateStore(path)
		if err != nil {
			t.Fatal(err)
		}
		runner := NewRunner(store, RetryPolicy{BaseDelay: time.Second}, nil, collector)
		runner.SetHandler(handler)
		for attempt := 0; attempt < 2; attempt++ {
			reports := runner.RunOnce(context.Background())
			if len(reports) != 1 || reports[0].Error == nil || reports[0].Handled != 0 || reports[0].Baseline != 0 {
				t.Fatalf("damaged state was not blocked: %#v", reports)
			}
		}
	}
	if collector.calls != 0 || len(handler.posts) != 0 {
		t.Fatalf("corrupt state allowed Fetch/Handle: %d/%d", collector.calls, len(handler.posts))
	}
}

func assertCollectorStateRecoveryBlocked(t *testing.T, store *StateStore) {
	t.Helper()
	if _, found, err := store.Load("x:creator"); err == nil || found {
		t.Fatalf("Load accepted unrecovered state: found=%v err=%v", found, err)
	}
	if _, err := store.List(); err == nil {
		t.Fatal("List accepted unrecovered state")
	}
	if err := store.Save(CollectorState{SourceKey: "x:creator", Cursor: "replacement", BaselineReady: true}); err == nil {
		t.Fatal("Save overwrote unrecovered state")
	}
}
