package migration

import (
	"encoding/json"
	"testing"
)

func TestParseSeenJournalRejectsNullHistoryAndMembers(t *testing.T) {
	cases := []string{
		"null",
		" \nnull\t",
		"[null]",
		`["https://x.com/a/status/1", null]`,
		`[null, "https://www.instagram.com/stories/b/2/"]`,
		"{}",
		"[1]",
		"[true]",
		`[["https://x.com/a/status/1"]]`,
	}
	for _, input := range cases {
		if entries, err := ParseSeenJournal([]byte(input)); err == nil {
			t.Fatalf("non-string-array history accepted as %d entries: %s", len(entries), input)
		}
	}
}

func TestParseSeenJournalPreservesExplicitEmptyAndExactStrings(t *testing.T) {
	entries, err := ParseSeenJournal([]byte("[]"))
	if err != nil || entries == nil || len(entries) != 0 {
		t.Fatalf("explicit empty array must remain valid: entries=%#v err=%v", entries, err)
	}
	want := []string{"", " https://x.com/AbC/status/123?ref=legacy ", "null"}
	input, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	entries, err = ParseSeenJournal(input)
	if err != nil || len(entries) != len(want) {
		t.Fatalf("valid strings rejected: entries=%#v err=%v", entries, err)
	}
	for index := range want {
		if entries[index] != want[index] {
			t.Fatalf("entry %d changed while parsing", index)
		}
	}
}

func TestClassifyEntryRejectsTruncatedIdentifiersAndExtraPath(t *testing.T) {
	inputs := []string{
		"https://x.com/a/status/123oops",
		"https://twitter.com/a/status/123/another",
		"https://x.com/a/status/123//",
		"https://x.com/a/status/123%2Fother",
		"https://x.com/a/status/123?query=bad value",
		"https://www.instagram.com/stories/b/456oops/",
		"https://www.instagram.com/stories/b/456/another",
		"https://www.instagram.com/stories/b/456//",
		"https://www.instagram.com/p/ABCdef/extra",
		"https://www.instagram.com/reel/ABCdef/extra",
		"https://www.instagram.com/reels/ABCdef/extra",
		"https://www.instagram.com/p/ABCdef%2Fextra",
	}
	for _, input := range inputs {
		if entry, ok := ClassifyEntry(input); ok {
			t.Fatalf("malformed key was truncated into a valid identity: %s => %+v", input, entry)
		}
	}
	plan := BuildPlan(inputs)
	if plan.Mapped != 0 || len(plan.Sources) != 0 || len(plan.Unmapped) != len(inputs) || plan.DedupeMigrationComplete {
		t.Fatalf("malformed keys must leave an explicit migration gap: %+v", plan)
	}
}

func TestClassifyEntryKeepsQueryFragmentAndTrailingSlash(t *testing.T) {
	cases := []struct {
		raw string
		key string
		id  string
	}{
		{"https://x.com/AbC/status/123/?s=20#media", "x:abc", "123"},
		{"https://twitter.com/AbC/status/123#media", "x:abc", "123"},
		{"https://www.instagram.com/stories/Ab.C/456/?utm_source=legacy", "instagram:ab.c", "456"},
	}
	for _, tc := range cases {
		entry, ok := ClassifyEntry(tc.raw)
		if !ok || entry.SourceKey != tc.key || entry.SeenID != tc.id || entry.NeedsManualMapping {
			t.Fatalf("valid canonical identity lost: %s => %+v (%t)", tc.raw, entry, ok)
		}
	}
}

func TestInstagramFeedHistoryCannotBeAssignedToStoryAccount(t *testing.T) {
	plan := BuildPlan([]string{
		"https://www.instagram.com/stories/known.person/789/",
		"https://www.instagram.com/p/Feed123/?igsh=legacy",
		"https://www.instagram.com/reel/Reel123/#legacy",
		"https://www.instagram.com/reels/Reels123/",
	})
	if len(plan.Sources) != 1 || plan.Sources[0].SourceKey != "instagram:known.person" ||
		len(plan.Sources[0].SeenIDs) != 1 || plan.Sources[0].SeenIDs[0] != "789" {
		t.Fatalf("feed history was attributed to a story account: %+v", plan.Sources)
	}
	if len(plan.NeedsManualMapping) != 3 || plan.Mapped != 1 || plan.DedupeMigrationComplete || !plan.RequiresExplicitEnable {
		t.Fatalf("unattributed feed history must keep the migration incomplete and disabled: %+v", plan)
	}
}

func TestClassifyEntryRejectsMalformedYoutubeKeys(t *testing.T) {
	inputs := []string{
		"youtube: :video",
		"youtube:channel: ",
		"youtube:channel:video/extra",
		"youtube:channel:video:extra",
		"youtube:channel:video?query",
		"youtube:channel:video#fragment",
		"youtube:channel:video with spaces",
	}
	for _, input := range inputs {
		if entry, ok := ClassifyEntry(input); ok {
			t.Fatalf("malformed YouTube key must not become a complete seed: %q => %+v", input, entry)
		}
	}
	plan := BuildPlan(inputs)
	if plan.Mapped != 0 || len(plan.Unmapped) != len(inputs) || plan.DedupeMigrationComplete {
		t.Fatalf("invalid YouTube identifiers must remain unmapped: %+v", plan)
	}
}
