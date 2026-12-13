// Package migration translates the legacy idol-monitor deduplication journal
// into seeds for the Go collectors' cursors.
//
// The tool is offline by construction: it reads a COPY of the old seen
// journal and writes fresh seed files into an output directory the operator
// chooses. It never touches the live collector state store, the runtime
// configuration, or any production data. New sources stay disabled until the
// operator explicitly adds them to collector_sources and authorizes the
// production switch.
//
// Honesty rules (P1-4): a seed never claims to be "the newest records" —
// the legacy journal carries no trustworthy per-entry timestamps, so the
// seed keeps every mappable identifier and lets the runtime's own cursor
// caps decide what to trim on first write-back. Entries that cannot be
// attributed to a real collector account (Instagram shortcodes) are
// reported as pending manual mapping, and while any gap exists the plan
// states that dedupe migration is incomplete and that auto-enabling a
// source would risk duplicate pushes.
package migration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Entry is one translated legacy seen key.
type Entry struct {
	// SourceKey is the Go collector source key the entry belongs to
	// (for example "x:someuser" or "youtube:somechannel").
	SourceKey string
	// SeenID is the stable content identifier the target collector stores in
	// its cursor's seen_ids list.
	SeenID string
	// Platform is "x", "instagram" or "youtube".
	Platform string
	// Raw is the original journal entry, kept for the audit report.
	Raw string
	// NeedsManualMapping marks entries whose account cannot be derived from
	// the URL itself (Instagram shortcodes). They are never seeded; the
	// report lists them for an operator decision.
	NeedsManualMapping bool
}

// SourceSeed is the per-source migration result. SeenIDs is COMPLETE: every
// mappable journal entry for this source is present. The collectors apply
// their own cursor caps when they first persist the state, and the plan
// never claims that a trimmed view would still cover the full history.
type SourceSeed struct {
	SourceKey string   `json:"source_key"`
	Platform  string   `json:"platform"`
	SeenIDs   []string `json:"seen_ids"`
}

// UnmappedEntry is a journal line the tool could not translate. It is never
// silently dropped: the report lists it so the operator can decide.
type UnmappedEntry struct {
	Raw    string `json:"raw"`
	Reason string `json:"reason"`
}

// Plan is the complete dry-run result.
type Plan struct {
	Sources  []SourceSeed    `json:"sources"`
	Unmapped []UnmappedEntry `json:"unmapped"`
	// NeedsManualMapping lists entries (Instagram shortcodes) whose real
	// collector account is unknown. They are excluded from the seeds, so
	// dedupe coverage has a gap until an operator maps them.
	NeedsManualMapping []UnmappedEntry `json:"needs_manual_mapping"`
	Mapped             int             `json:"mapped"`
	Total              int             `json:"total"`
	// DedupeMigrationComplete is true only when every journal entry either
	// landed in a seed or was a verbatim duplicate. Any unmapped entry or
	// pending manual mapping makes this false: seeding is then partial, and
	// enabling such a source risks re-pushing content the old monitor
	// already delivered.
	DedupeMigrationComplete bool `json:"dedupe_migration_complete"`
	// RequiresExplicitEnable documents that the seeds alone never turn a
	// source on: collector_sources and a production switch stay a separate,
	// authorized decision. There is no configuration in which a migrated
	// source starts enabled.
	RequiresExplicitEnable bool `json:"requires_explicit_enable"`
}

var (
	xStatusPattern     = regexp.MustCompile(`^https?://(?:www\.)?(?:x|twitter)\.com/([A-Za-z0-9._]{1,20})/status/(\d+)/?(?:[?#][^\s]*)?$`)
	instagramPattern   = regexp.MustCompile(`^https?://(?:www\.)?instagram\.com/(?:stories/([A-Za-z0-9._]{1,40})/(\d+)|p/([A-Za-z0-9_-]+)|reel/([A-Za-z0-9_-]+)|reels/([A-Za-z0-9_-]+))/?(?:[?#][^\s]*)?$`)
	youtubeSeenPattern = regexp.MustCompile(`^youtube:([^:\s]+):([A-Za-z0-9_-]+)$`)
)

// ParseSeenJournal decodes the legacy journal: a JSON array of strings,
// sorted by the old monitor but order-insensitive here. Anything else is an
// error, so a corrupt copy can never silently produce an empty migration.
func ParseSeenJournal(data []byte) ([]string, error) {
	// JSON null is not an empty history. Pointers also distinguish a null
	// array member from the empty string, which must remain an unmapped key.
	var decoded []*string
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, fmt.Errorf("legacy seen journal is not a JSON string array: %w", err)
	}
	if decoded == nil {
		return nil, fmt.Errorf("legacy seen journal must be a JSON string array, not null")
	}
	entries := make([]string, len(decoded))
	for index, entry := range decoded {
		if entry == nil {
			return nil, fmt.Errorf("legacy seen journal entry %d is not a string", index)
		}
		entries[index] = *entry
	}
	return entries, nil
}

// ClassifyEntry translates one legacy seen key into a collector seed entry.
// ok is false for keys that belong to no supported platform. Instagram
// post/reel shortcodes classify with NeedsManualMapping: the URL carries no
// account, so guessing one would mis-attribute the entry.
func ClassifyEntry(raw string) (Entry, bool) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return Entry{}, false
	}
	if match := xStatusPattern.FindStringSubmatch(key); match != nil {
		return Entry{
			SourceKey: "x:" + strings.ToLower(match[1]),
			SeenID:    match[2],
			Platform:  "x",
			Raw:       key,
		}, true
	}
	if match := instagramPattern.FindStringSubmatch(key); match != nil {
		if match[1] != "" {
			return Entry{
				SourceKey: "instagram:" + strings.ToLower(match[1]),
				SeenID:    match[2],
				Platform:  "instagram",
				Raw:       key,
			}, true
		}
		shortcode := match[3]
		if shortcode == "" {
			shortcode = match[4]
		}
		if shortcode == "" {
			shortcode = match[5]
		}
		if shortcode == "" {
			return Entry{}, false
		}
		return Entry{
			Platform:           "instagram",
			SeenID:             shortcode,
			Raw:                key,
			NeedsManualMapping: true,
		}, true
	}
	if match := youtubeSeenPattern.FindStringSubmatch(key); match != nil {
		return Entry{
			SourceKey: "youtube:" + strings.ToLower(strings.TrimSpace(match[1])),
			SeenID:    strings.TrimSpace(match[2]),
			Platform:  "youtube",
			Raw:       key,
		}, true
	}
	return Entry{}, false
}

// BuildPlan translates the whole journal into per-source seeds. It is a pure
// function of its input: the same journal always produces the same plan, so
// re-running after a restart cannot drift, and duplicate journal entries
// collapse into one seed. The legacy journal carries no trustworthy
// per-entry timestamps, so no "newest tail" selection is performed — every
// mappable identifier is seeded verbatim.
func BuildPlan(raw []string) Plan {
	plan := Plan{Total: len(raw), RequiresExplicitEnable: true}
	type accumulator struct {
		platform string
		seen     map[string]struct{}
		order    []string
	}
	acc := map[string]*accumulator{}
	for _, rawKey := range raw {
		entry, ok := ClassifyEntry(rawKey)
		if !ok {
			plan.Unmapped = append(plan.Unmapped, UnmappedEntry{
				Raw:    rawKey,
				Reason: "no mapping rule for this legacy key format",
			})
			continue
		}
		if entry.NeedsManualMapping {
			plan.NeedsManualMapping = append(plan.NeedsManualMapping, UnmappedEntry{
				Raw:    entry.Raw,
				Reason: "Instagram shortcode carries no account; map it to the real collector account manually before it can be seeded",
			})
			continue
		}
		bucket, exists := acc[entry.SourceKey]
		if !exists {
			bucket = &accumulator{platform: entry.Platform, seen: map[string]struct{}{}}
			acc[entry.SourceKey] = bucket
		}
		if _, duplicate := bucket.seen[entry.SeenID]; duplicate {
			continue
		}
		bucket.seen[entry.SeenID] = struct{}{}
		bucket.order = append(bucket.order, entry.SeenID)
		plan.Mapped++
	}
	for sourceKey, bucket := range acc {
		ids := append([]string(nil), bucket.order...)
		sort.Strings(ids)
		plan.Sources = append(plan.Sources, SourceSeed{
			SourceKey: sourceKey,
			Platform:  bucket.platform,
			SeenIDs:   ids,
		})
	}
	sort.Slice(plan.Sources, func(i, j int) bool { return plan.Sources[i].SourceKey < plan.Sources[j].SourceKey })
	sort.Slice(plan.Unmapped, func(i, j int) bool { return plan.Unmapped[i].Raw < plan.Unmapped[j].Raw })
	sort.Slice(plan.NeedsManualMapping, func(i, j int) bool { return plan.NeedsManualMapping[i].Raw < plan.NeedsManualMapping[j].Raw })
	plan.DedupeMigrationComplete = len(plan.Unmapped) == 0 && len(plan.NeedsManualMapping) == 0
	return plan
}

// CursorJSON renders the collector cursor for one source seed. Both the
// social feed and the YouTube collector decode a JSON object with seen_ids;
// a seed therefore blends into a runtime-written cursor without conversion.
// The full id list is written on purpose: the runtime applies its own caps
// on first write-back, and trimming here would silently drop history.
func (s SourceSeed) CursorJSON() ([]byte, error) {
	return json.MarshalIndent(map[string][]string{"seen_ids": s.SeenIDs}, "", "  ")
}

// seedRelPath builds the seed file path for one source. Seeds live under a
// per-platform directory and the key is sanitized; a collision between two
// distinct source keys is refused instead of letting one seed overwrite
// another.
func seedRelPath(seed SourceSeed, used map[string]string) (string, error) {
	switch seed.Platform {
	case "x", "instagram", "youtube":
	default:
		return "", fmt.Errorf("unsupported seed platform")
	}
	if !strings.HasPrefix(seed.SourceKey, seed.Platform+":") || strings.TrimSpace(strings.TrimPrefix(seed.SourceKey, seed.Platform+":")) == "" {
		return "", fmt.Errorf("seed source key does not match its platform")
	}
	safe := strings.NewReplacer(":", "_", "/", "_", "\\", "_", "..", "__").Replace(seed.SourceKey)
	if safe == "" || safe == "." {
		return "", fmt.Errorf("source key %q cannot be turned into a safe file name", seed.SourceKey)
	}
	rel := filepath.Join("seeds", seed.Platform, safe+".json")
	if previous, collision := used[rel]; collision {
		return "", fmt.Errorf("file name collision: source keys %q and %q both map to %s; refusing to overwrite a seed", previous, seed.SourceKey, rel)
	}
	used[rel] = seed.SourceKey
	return rel, nil
}

// WriteSeeds materializes a plan into a fresh output directory:
//   - plan.json   the full audit report,
//   - seeds/<platform>/<source_key>.json  the cursor JSON ready for
//     CollectorState.
//
// The directory is claimed with an exclusive mkdir. All seeds are validated
// before that claim, and plan.json is published only after every seed has
// been written and closed. A failed write may leave an incomplete directory,
// but never a published plan; it is not automatically removed because a
// different process may have written files there. Choose a fresh directory
// for a retry. Nothing is imported into a running collector.
func WriteSeeds(plan Plan, outDir string) error {
	if strings.TrimSpace(outDir) == "" {
		return fmt.Errorf("output directory is required")
	}
	outDir = filepath.Clean(outDir)
	report, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	type output struct {
		rel  string
		data []byte
	}
	outputs := make([]output, 0, len(plan.Sources))
	used := map[string]string{}
	for _, seed := range plan.Sources {
		rel, err := seedRelPath(seed, used)
		if err != nil {
			return err
		}
		cursor, err := seed.CursorJSON()
		if err != nil {
			return err
		}
		outputs = append(outputs, output{rel: rel, data: cursor})
	}
	if err := os.MkdirAll(filepath.Dir(outDir), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(outDir, 0o700); err != nil {
		return fmt.Errorf("claim fresh output directory: %w", err)
	}
	for _, item := range outputs {
		if err := os.MkdirAll(filepath.Join(outDir, filepath.Dir(item.rel)), 0o700); err != nil {
			return err
		}
		if err := writeNewFile(filepath.Join(outDir, item.rel), item.data); err != nil {
			return err
		}
	}
	// Keep the prepared report so no failure path has to delete a file that
	// another process could have replaced. Linking is atomic and fails if
	// plan.json already exists; unlike rename it cannot replace the target.
	prepared := filepath.Join(outDir, ".plan.json.pending")
	if err := writeNewFile(prepared, report); err != nil {
		return err
	}
	if err := os.Link(prepared, filepath.Join(outDir, "plan.json")); err != nil {
		return fmt.Errorf("publish completed migration plan: %w", err)
	}
	return nil
}

func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
