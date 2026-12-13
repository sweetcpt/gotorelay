package migration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sampleJournal() []string {
	return []string{
		"https://x.com/SomeUser/status/1234567890123456789",
		"https://twitter.com/someuser/status/1234567890123456789", // duplicate of the X entry via the old domain
		"https://x.com/SomeUser/status/999",
		"https://www.instagram.com/stories/Some.One/4567/",
		"https://www.instagram.com/p/ABCdef123_-/",
		"youtube:SampleCreator:dQw4w9WgXcQ",
		"youtube:samplecreator:dQw4w9WgXcQ", // duplicate with different case
		"some unrelated legacy key",
	}
}

func TestClassifyEntryMapsAllPlatforms(t *testing.T) {
	cases := []struct {
		raw           string
		sourceKey     string
		seenID        string
		platform      string
		manualMapping bool
	}{
		{"https://x.com/SomeUser/status/1234567890123456789", "x:someuser", "1234567890123456789", "x", false},
		{"https://twitter.com/old_name/status/42", "x:old_name", "42", "x", false},
		{"https://www.instagram.com/stories/A.B/4567/", "instagram:a.b", "4567", "instagram", false},
		{"https://www.instagram.com/p/ABCdef123_/", "", "ABCdef123_", "instagram", true},
		{"https://www.instagram.com/reel/Reel99/", "", "Reel99", "instagram", true},
		{"youtube:Channel:dQw4w9WgXcQ", "youtube:channel", "dQw4w9WgXcQ", "youtube", false},
	}
	for _, tc := range cases {
		entry, ok := ClassifyEntry(tc.raw)
		if !ok {
			t.Fatalf("%s: expected a mapping", tc.raw)
		}
		if entry.SourceKey != tc.sourceKey || entry.SeenID != tc.seenID || entry.Platform != tc.platform {
			t.Fatalf("%s: got %+v", tc.raw, entry)
		}
		if entry.NeedsManualMapping != tc.manualMapping {
			t.Fatalf("%s: NeedsManualMapping = %t, want %t", tc.raw, entry.NeedsManualMapping, tc.manualMapping)
		}
	}
	if _, ok := ClassifyEntry("some unrelated legacy key"); ok {
		t.Fatal("unmapped keys must not classify")
	}
	if _, ok := ClassifyEntry("   "); ok {
		t.Fatal("blank keys must not classify")
	}
}

func TestBuildPlanIsDeterministicAndDeduplicates(t *testing.T) {
	first := BuildPlan(sampleJournal())
	second := BuildPlan(sampleJournal())
	firstJSON, _ := json.Marshal(first)
	secondJSON, _ := json.Marshal(second)
	if string(firstJSON) != string(secondJSON) {
		t.Fatal("the same journal must always produce the same plan (restart safety)")
	}
	if first.Total != len(sampleJournal()) || first.Mapped != 4 {
		t.Fatalf("mapped/total = %d/%d, want 4/%d", first.Mapped, first.Total, len(sampleJournal()))
	}
	byKey := map[string]SourceSeed{}
	for _, seed := range first.Sources {
		byKey[seed.SourceKey] = seed
	}
	if seed, ok := byKey["x:someuser"]; !ok || len(seed.SeenIDs) != 2 {
		t.Fatalf("x:someuser seed = %#v, want two deduplicated ids", seed)
	}
	if seed, ok := byKey["youtube:samplecreator"]; !ok || len(seed.SeenIDs) != 1 {
		t.Fatalf("youtube seed must collapse the case-duplicate: %#v", seed)
	}
	// Instagram shortcodes are pending manual mapping, never seeded.
	if _, ok := byKey["instagram:shortcode:abcdef123_"]; ok {
		t.Fatal("shortcode entries must not become seeds")
	}
	if len(first.NeedsManualMapping) != 1 || !strings.Contains(first.NeedsManualMapping[0].Raw, "/p/ABCdef123_") {
		t.Fatalf("manual mapping list = %#v", first.NeedsManualMapping)
	}
	if len(first.Unmapped) != 1 || first.Unmapped[0].Raw != "some unrelated legacy key" {
		t.Fatalf("unmapped entries = %#v", first.Unmapped)
	}
	// With an unmapped key and a pending manual mapping the dedupe migration
	// is incomplete, and the plan must say so.
	if first.DedupeMigrationComplete {
		t.Fatal("a plan with gaps must not claim complete dedupe migration")
	}
	if !first.RequiresExplicitEnable {
		t.Fatal("the plan must state that sources stay disabled until explicitly enabled")
	}
}

func TestBuildPlanCompleteWhenNoGaps(t *testing.T) {
	plan := BuildPlan([]string{
		"https://x.com/a/status/1",
		"youtube:b:vid",
		"https://www.instagram.com/stories/c/9/",
	})
	if !plan.DedupeMigrationComplete {
		t.Fatalf("a fully mapped plan must be complete: unmapped=%#v manual=%#v", plan.Unmapped, plan.NeedsManualMapping)
	}
}

// itoa and pad build fixed-width video ids so reverse-order journals have a
// deterministic lexical shape for the truncation tests.
func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	digits := ""
	for i > 0 {
		digits = string(rune('0'+i%10)) + digits
		i /= 10
	}
	return digits
}

func pad(i int) string {
	digits := itoa(i)
	for len(digits) < 4 {
		digits = "0" + digits
	}
	return digits
}

// TestOverCapSeedKeepsEveryIdentifier pins the P1-4 rule: no lexical
// "newest tail" truncation. A journal larger than the runtime cursor cap is
// seeded in full — in reverse lexical order on purpose, so a naive
// sort-and-keep-tail would drop exactly the entries an operator would
// expect first. The runtime trims its own cursor on first write-back; the
// plan never claims a trimmed seed still covers history.
func TestOverCapSeedKeepsEveryIdentifier(t *testing.T) {
	const total = 501
	raw := make([]string, 0, total)
	for i := total - 1; i >= 0; i-- {
		raw = append(raw, "youtube:chan:vid"+pad(i))
	}
	plan := BuildPlan(raw)
	if len(plan.Sources) != 1 {
		t.Fatalf("sources = %d, want 1", len(plan.Sources))
	}
	seed := plan.Sources[0]
	if len(seed.SeenIDs) != total {
		t.Fatalf("seed ids = %d, want %d (no truncation)", len(seed.SeenIDs), total)
	}
	seen := map[string]bool{}
	for _, id := range seed.SeenIDs {
		seen[id] = true
	}
	for i := 0; i < total; i++ {
		if !seen["vid"+pad(i)] {
			t.Fatalf("input id vid%s was dropped by the migration", pad(i))
		}
	}
	if !plan.DedupeMigrationComplete {
		t.Fatal("an oversized journal is still fully seeded; the plan must not report a gap")
	}
}

func TestCursorJSONMatchesCollectorFormat(t *testing.T) {
	seed := SourceSeed{SourceKey: "x:a", Platform: "x", SeenIDs: []string{"1", "2"}}
	data, err := seed.CursorJSON()
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		SeenIDs []string `json:"seen_ids"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("cursor JSON must decode like a collector cursor: %v", err)
	}
	if len(decoded.SeenIDs) != 2 {
		t.Fatalf("seen_ids = %#v", decoded.SeenIDs)
	}
}

func TestWriteSeedsCreatesFreshDirectoryAndRollsBack(t *testing.T) {
	plan := BuildPlan(sampleJournal())
	outDir := filepath.Join(t.TempDir(), "migration-out")
	if err := WriteSeeds(plan, outDir); err != nil {
		t.Fatal(err)
	}
	report, err := os.ReadFile(filepath.Join(outDir, "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decoded Plan
	if err := json.Unmarshal(report, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Mapped != plan.Mapped {
		t.Fatal("plan report lost entries")
	}
	if _, err := os.Stat(filepath.Join(outDir, "seeds", "x", "x_someuser.json")); err != nil {
		t.Fatalf("cursor seed missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "seeds", "youtube", "youtube_samplecreator.json")); err != nil {
		t.Fatalf("youtube cursor seed missing: %v", err)
	}

	// Rollback is directory deletion and nothing else.
	if err := os.RemoveAll(outDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(outDir); !os.IsNotExist(err) {
		t.Fatal("rollback must leave nothing behind")
	}
}

// TestWriteSeedsRefusesFilenameCollision pins the ownership rule: two
// distinct source keys whose sanitized names collide (the account ".."
// sanitizes exactly like "__") must abort the write instead of letting one
// seed silently overwrite the other.
func TestWriteSeedsRefusesFilenameCollision(t *testing.T) {
	plan := BuildPlan([]string{
		"https://x.com/../status/1",
		"https://x.com/__/status/2",
	})
	if len(plan.Sources) != 2 {
		t.Fatalf("sources = %d, want 2 distinct keys", len(plan.Sources))
	}
	outDir := filepath.Join(t.TempDir(), "collision-out")
	if err := WriteSeeds(plan, outDir); err == nil {
		t.Fatal("a filename collision must refuse the write")
	} else if !strings.Contains(err.Error(), "collision") {
		t.Fatalf("unexpected refusal reason: %v", err)
	}
}

func TestWriteSeedsRefusesExistingDirectory(t *testing.T) {
	plan := BuildPlan(sampleJournal())
	outDir := t.TempDir() // already exists
	if err := WriteSeeds(plan, outDir); err == nil {
		t.Fatal("writing into an existing directory must be refused so a re-run cannot merge silently")
	}
}

func TestParseSeenJournalRejectsCorruptCopy(t *testing.T) {
	if _, err := ParseSeenJournal([]byte("{not an array}")); err == nil {
		t.Fatal("a corrupt journal must be an error, never an empty migration")
	}
	if _, err := ParseSeenJournal([]byte(`["https://x.com/a/status/1"]`)); err != nil {
		t.Fatalf("valid journal rejected: %v", err)
	}
}
