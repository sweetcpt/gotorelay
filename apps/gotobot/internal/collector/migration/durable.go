package migration

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gotobot/internal/collector"
)

// PrivateReview is the restricted, Git-external result of the actual old seen
// classification. It carries private content identifiers and must never be
// logged, committed or published.
type PrivateReview struct {
	FormatVersion        int             `json:"format_version"`
	SourceSnapshotSHA256 string          `json:"source_snapshot_sha256"`
	Sources              []SourceSeed    `json:"sources"`
	Unmapped             []UnmappedEntry `json:"unmapped"`
	NeedsManualMapping   []UnmappedEntry `json:"needs_manual_mapping"`
}

// VerifiedIdentity is an operator-supplied, separately evidenced crosswalk;
// absence of one is NOT permission to infer AccountID from the URL handle.
// EvidenceRef must identify an externally reviewed source, not a claim by CLI.
type VerifiedIdentity struct {
	LegacySourceKey string `json:"legacy_source_key"`
	// AccountID is the EXACT existing internal Registry/Binding/Archive key.
	// It can be a username. Never silently substitute PlatformUserID.
	AccountID      string `json:"account_id"`
	PlatformUserID string `json:"platform_user_id"`
	PersonID       string `json:"person_id"`
	BindingID      string `json:"binding_id"`
	SourceID       string `json:"source_id"`
	ProfileURL     string `json:"profile_url"`
	EvidenceRef    string `json:"evidence_ref"`
}

// DurablePlan is an offline REVIEW artifact, never applied by the CLI.
// Every seed is legacy_seen/accepted_unverified, with no fictitious task or
// completed delivery receipt. Manual IG posts, abnormal Stories and missing
// account identities stay outside this plan.
type DurablePlan struct {
	FormatVersion               int                            `json:"format_version"`
	SnapshotSHA256              string                         `json:"snapshot_sha256"`
	ProposedArchiveSeeds        []collectors.LegacyArchiveSeed `json:"proposed_archive_seeds"`
	ClassifiedIDs               int                            `json:"classified_ids"`
	VerifiedIdentityIDs         int                            `json:"verified_identity_ids"`
	IdentityUnverifiedIDs       int                            `json:"identity_unverified_ids"`
	VerifiedIdentitySources     int                            `json:"verified_identity_sources"`
	UnverifiedIdentitySources   int                            `json:"unverified_identity_sources"`
	IndependentIGPosts          int                            `json:"independent_ig_posts"`
	NonNumericStoriesPending    int                            `json:"non_numeric_stories_pending"`
	DeliveryCompletedByReceipts int                            `json:"delivery_completed_by_receipts"`
	ArchiveImportApplied        bool                           `json:"archive_import_applied"`
	CutoverReady                bool                           `json:"cutover_ready"`
}

var stableNumericAccount = regexp.MustCompile(`^[0-9]+$`)
var stableContentID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
var sha256Lower = regexp.MustCompile(`^[0-9a-f]{64}$`)

// PrepareDurablePlan does not access the production system, config, ledger or
// archive. It refuses malformed identity records before producing any output.
func PrepareDurablePlan(review PrivateReview, verified []VerifiedIdentity) (DurablePlan, error) {
	if review.FormatVersion != 1 || !sha256Lower.MatchString(review.SourceSnapshotSHA256) {
		return DurablePlan{}, errors.New("private review identity or version invalid")
	}
	out := DurablePlan{FormatVersion: 1, SnapshotSHA256: review.SourceSnapshotSHA256,
		IndependentIGPosts:       len(review.NeedsManualMapping),
		NonNumericStoriesPending: len(review.Unmapped)}
	sourceMap := make(map[string]SourceSeed, len(review.Sources))
	for _, source := range review.Sources {
		if source.Platform != "x" && source.Platform != "instagram" && source.Platform != "youtube" {
			return DurablePlan{}, errors.New("unsupported legacy source platform")
		}
		if !strings.HasPrefix(source.SourceKey, source.Platform+":") ||
			strings.TrimPrefix(source.SourceKey, source.Platform+":") == "" {
			return DurablePlan{}, errors.New("malformed legacy source identity")
		}
		if _, exists := sourceMap[source.SourceKey]; exists {
			return DurablePlan{}, errors.New("duplicate legacy source identity")
		}
		if len(source.SeenIDs) == 0 {
			return DurablePlan{}, errors.New("empty legacy seen source")
		}
		ids := make(map[string]bool, len(source.SeenIDs))
		for _, id := range source.SeenIDs {
			if !stableContentID.MatchString(id) || ids[id] {
				return DurablePlan{}, errors.New("invalid or duplicate legacy content identifier")
			}
			ids[id] = true
		}
		sourceMap[source.SourceKey] = source
		out.ClassifiedIDs += len(source.SeenIDs)
	}
	identityMap := make(map[string]VerifiedIdentity, len(verified))
	usedAccounts := make(map[string]string, len(verified))
	usedBindings := make(map[string]string, len(verified))
	usedSources := make(map[string]string, len(verified))
	for _, entry := range verified {
		source, ok := sourceMap[entry.LegacySourceKey]
		if !ok {
			return DurablePlan{}, errors.New("identity crosswalk has an unknown legacy source")
		}
		if _, exists := identityMap[entry.LegacySourceKey]; exists {
			return DurablePlan{}, errors.New("duplicate identity crosswalk")
		}
		if strings.TrimSpace(entry.AccountID) == "" || strings.ContainsAny(entry.AccountID, ":/\\\r\n\x00") ||
			!stableNumericAccount.MatchString(entry.PlatformUserID) ||
			strings.Trim(entry.PlatformUserID, "0") == "" ||
			strings.TrimSpace(entry.SourceID) == "" || strings.TrimSpace(entry.PersonID) == "" ||
			strings.TrimSpace(entry.BindingID) == "" || strings.TrimSpace(entry.EvidenceRef) == "" {
			return DurablePlan{}, errors.New("existing account key, separate numeric platform user ID and identity evidence required")
		}
		if strings.ContainsAny(entry.PersonID+entry.BindingID+entry.SourceID+entry.EvidenceRef, "\r\n\x00") {
			return DurablePlan{}, errors.New("identity evidence contains control characters")
		}
		if source.Platform != "x" && source.Platform != "instagram" {
			return DurablePlan{}, errors.New("social identity evidence cannot be used for another platform")
		}
		u, err := url.Parse(entry.ProfileURL)
		legacyHandle := strings.TrimPrefix(source.SourceKey, source.Platform+":")
		if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return DurablePlan{}, errors.New("verified profile locator is invalid")
		}
		host := strings.ToLower(u.Hostname())
		allowHost := (source.Platform == "x" && (host == "x.com" || host == "twitter.com")) ||
			(source.Platform == "instagram" && host == "www.instagram.com")
		if !allowHost || u.Port() != "" || !strings.EqualFold(strings.Trim(u.Path, "/"), legacyHandle) ||
			strings.Count(strings.Trim(u.Path, "/"), "/") != 0 {
			return DurablePlan{}, errors.New("profile locator does not match legacy source handle")
		}
		// Compare collisions using the immutable platform ID rather than the
		// mutable handle-shaped internal AccountID, AND check routing-key reuse.
		accountKey := source.Platform + ":" + entry.PlatformUserID
		if old, clash := usedAccounts[accountKey]; clash && old != entry.LegacySourceKey {
			return DurablePlan{}, errors.New("different legacy handles map to one account; manual reconciliation required")
		}
		bindingKey := entry.PersonID + ":" + entry.BindingID
		if old, clash := usedBindings[bindingKey]; clash && old != entry.LegacySourceKey {
			return DurablePlan{}, errors.New("binding reused for multiple source identities")
		}
		if old, clash := usedSources[entry.SourceID]; clash && old != entry.LegacySourceKey {
			return DurablePlan{}, errors.New("source registry ID reused for different legacy identities")
		}
		usedAccounts[accountKey] = entry.LegacySourceKey
		usedBindings[bindingKey] = entry.LegacySourceKey
		usedSources[entry.SourceID] = entry.LegacySourceKey
		identityMap[entry.LegacySourceKey] = entry
	}
	keys := make([]string, 0, len(sourceMap))
	for key := range sourceMap {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		source := sourceMap[key]
		mapping, exists := identityMap[key]
		if !exists {
			out.IdentityUnverifiedIDs += len(source.SeenIDs)
			out.UnverifiedIdentitySources++
			continue
		}
		out.VerifiedIdentitySources++
		out.VerifiedIdentityIDs += len(source.SeenIDs)
		for _, id := range source.SeenIDs {
			out.ProposedArchiveSeeds = append(out.ProposedArchiveSeeds, collectors.LegacyArchiveSeed{
				Post: collectors.CollectedPost{
					Source: collectors.SourceIdentity{Platform: source.Platform, Account: mapping.AccountID, ContentID: id},
					Kind:   "legacy_seen_accepted_unverified",
				},
				Status: collectors.ArchiveLegacySeen,
			})
		}
	}
	// No delivery_complete claims or production eligibility are derivable from
	// an old seen journal even when every handle/account mapping is reviewed.
	return out, nil
}

// PrepareDurablePlanForExistingBindings binds the operator's separately
// evidenced digital ID to the ORIGINAL routing key in the actual existing
// People/Binding/Registry snapshot. A source alias cannot move the Archive
// tombstone to a new key without an explicit impact review.
func PrepareDurablePlanForExistingBindings(review PrivateReview, bindings []ExistingBindingSnapshot, verified []VerifiedIdentity) (DurablePlan, error) {
	_, candidates, err := MatchExistingPeopleBindings(review, bindings)
	if err != nil {
		return DurablePlan{}, errors.New("existing binding snapshot is not valid")
	}
	byLegacy := make(map[string]ExistingBindingCandidate, len(candidates))
	for _, candidate := range candidates {
		byLegacy[candidate.LegacySourceKey] = candidate
	}
	for _, mapped := range verified {
		old, ok := byLegacy[mapped.LegacySourceKey]
		if !ok || old.AccountID != mapped.AccountID ||
			old.PersonID != mapped.PersonID || old.BindingID != mapped.BindingID ||
			old.SourceID != mapped.SourceID ||
			old.ProfileURL != mapped.ProfileURL {
			return DurablePlan{}, errors.New("evidenced platform account cannot be reconciled with existing routing key or binding")
		}
	}
	return PrepareDurablePlan(review, verified)
}

func ReadPrivateReview(raw []byte) (PrivateReview, error) {
	var review PrivateReview
	if err := json.Unmarshal(raw, &review); err != nil {
		return PrivateReview{}, fmt.Errorf("invalid private review JSON")
	}
	return review, nil
}

// WritePrivateDurablePlan saves private IDs only to a fresh child of the
// existing restricted review directory; it cannot export them elsewhere.
// The parent ACL is responsible for Windows access control inheritance.
func WritePrivateDurablePlan(plan DurablePlan, reviewPath, outDir string) error {
	return writeRestrictedReviewArtifact(reviewPath, outDir, "durable-review.json", plan)
}

// WritePrivateBindingCandidates keeps reused Person/Binding identifiers next
// to the existing restricted review. They are NEVER delivery-complete seeds.
func WritePrivateBindingCandidates(reviewPath, outDir string, candidates []ExistingBindingCandidate) error {
	return writeRestrictedReviewArtifact(reviewPath, outDir, "existing-binding-candidates.private.json", candidates)
}

func writeRestrictedReviewArtifact(reviewPath, outDir, name string, value any) error {
	if !filepath.IsAbs(reviewPath) || !filepath.IsAbs(outDir) ||
		filepath.Dir(filepath.Clean(outDir)) != filepath.Dir(filepath.Clean(reviewPath)) {
		return errors.New("private output must be a child of the restricted review directory")
	}
	for dir := filepath.Clean(outDir); ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return errors.New("private output inside Git checkout")
		} else if !errors.Is(err, os.ErrNotExist) {
			return errors.New("cannot verify private destination")
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	if err := os.Mkdir(outDir, 0o700); err != nil {
		return errors.New("cannot claim fresh private output directory")
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return errors.New("cannot encode private archive proposal")
	}
	if err := writeNewFile(filepath.Join(outDir, name), data); err != nil {
		return errors.New("cannot write private archive proposal")
	}
	return nil
}
