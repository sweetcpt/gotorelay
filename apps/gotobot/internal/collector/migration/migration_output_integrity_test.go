package migration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

func TestWriteSeedsAcceptsTrailingSeparatorButStillRefusesReuse(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out") + string(filepath.Separator)
	plan := BuildPlan([]string{"https://x.com/a/status/1"})
	if err := WriteSeeds(plan, out); err != nil {
		t.Fatalf("fresh directory with trailing separator must be accepted: %v", err)
	}
	if err := WriteSeeds(plan, out); err == nil {
		t.Fatal("trailing separator must not bypass exclusive ownership on a re-run")
	}
}

func TestWriteSeedsConcurrentWritersCannotMerge(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	const writers = 32
	start := make(chan struct{})
	results := make(chan error, writers)
	var ready sync.WaitGroup
	ready.Add(writers)
	for i := 0; i < writers; i++ {
		go func(i int) {
			plan := BuildPlan([]string{fmt.Sprintf("https://x.com/a/status/%d", i+1)})
			ready.Done()
			<-start
			results <- WriteSeeds(plan, out)
		}(i)
	}
	ready.Wait()
	close(start)
	succeeded := 0
	for i := 0; i < writers; i++ {
		if <-results == nil {
			succeeded++
		}
	}
	if succeeded != 1 {
		t.Fatalf("successful writers = %d, want exactly one directory owner", succeeded)
	}
	planData, err := os.ReadFile(filepath.Join(out, "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	var plan Plan
	if err := json.Unmarshal(planData, &plan); err != nil {
		t.Fatal(err)
	}
	cursorData, err := os.ReadFile(filepath.Join(out, "seeds", "x", "x_a.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cursor struct {
		SeenIDs []string `json:"seen_ids"`
	}
	if err := json.Unmarshal(cursorData, &cursor); err != nil {
		t.Fatal(err)
	}
	if len(plan.Sources) != 1 || !reflect.DeepEqual(cursor.SeenIDs, plan.Sources[0].SeenIDs) {
		t.Fatal("completed plan and cursor must belong to the same writer")
	}
}

func TestWriteSeedsRejectsUnsafePlatformBeforeClaim(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(outside, "x_a.json")
	if err := os.WriteFile(sentinel, []byte("keep-existing-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(root, "out")
	plan := Plan{Sources: []SourceSeed{{Platform: "../../outside", SourceKey: "x:a", SeenIDs: []string{"1"}}}}
	if err := WriteSeeds(plan, out); err == nil {
		t.Fatal("unsafe platform must be rejected")
	}
	data, err := os.ReadFile(sentinel)
	if err != nil || string(data) != "keep-existing-data" {
		t.Fatal("a migration must never overwrite files outside its fresh output")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("invalid plans must be rejected before claiming an output directory")
	}
}

func TestWriteSeedsCollisionDoesNotPublishPartialPlan(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	plan := Plan{Sources: []SourceSeed{
		{Platform: "x", SourceKey: "x:..", SeenIDs: []string{"1"}},
		{Platform: "x", SourceKey: "x:__", SeenIDs: []string{"2"}},
	}}
	if err := WriteSeeds(plan, out); err == nil {
		t.Fatal("colliding output names must be rejected")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("a collision must not leave a full plan beside partial seeds")
	}
}

func TestWriteSeedsWriteFailureDoesNotPublishCompletion(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	plan := Plan{Sources: []SourceSeed{
		{Platform: "x", SourceKey: "x:a", SeenIDs: []string{"1"}},
		{Platform: "x", SourceKey: "x:invalid\x00name", SeenIDs: []string{"2"}},
	}}
	if err := WriteSeeds(plan, out); err == nil {
		t.Fatal("an unrepresentable filename must fail")
	}
	if _, err := os.Stat(filepath.Join(out, "plan.json")); !os.IsNotExist(err) {
		t.Fatal("a failed write must not publish a completed migration plan")
	}
	// Failed output is retained for inspection; the tool must not recursively
	// remove a directory into which another process could have written.
	if _, err := os.Stat(out); err != nil {
		t.Fatal("incomplete output must be retained rather than recursively cleaned")
	}
	if err := WriteSeeds(BuildPlan([]string{"https://x.com/a/status/3"}), out); err == nil {
		t.Fatal("an incomplete output directory must still block implicit merge/retry")
	}
}

func TestWriteSeedsPreservesEveryCursorIDInCompletedOutput(t *testing.T) {
	const count = 1201
	raw := make([]string, 0, count)
	for i := 0; i < count; i++ {
		raw = append(raw, fmt.Sprintf("https://x.com/a/status/%d", i+1))
	}
	plan := BuildPlan(raw)
	out := filepath.Join(t.TempDir(), "out")
	if err := WriteSeeds(plan, out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(out, "seeds", "x", "x_a.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cursor struct {
		SeenIDs []string `json:"seen_ids"`
	}
	if err := json.Unmarshal(data, &cursor); err != nil {
		t.Fatal(err)
	}
	if len(cursor.SeenIDs) != count || !reflect.DeepEqual(cursor.SeenIDs, plan.Sources[0].SeenIDs) {
		t.Fatal("output cursor must preserve the complete planned history beyond runtime caps")
	}
	data, err = os.ReadFile(filepath.Join(out, "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	var completed Plan
	if err := json.Unmarshal(data, &completed); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(completed, plan) {
		t.Fatal("completion report must match the plan used to write every seed")
	}
}
