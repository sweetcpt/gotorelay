package migration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotobot/internal/collector"
)

func syntheticPrivateReview() PrivateReview {
	return PrivateReview{
		FormatVersion:        1,
		SourceSnapshotSHA256: strings.Repeat("a", 64),
		Sources: []SourceSeed{
			{Platform: "x", SourceKey: "x:demo", SeenIDs: []string{"101", "102"}},
			{Platform: "instagram", SourceKey: "instagram:example", SeenIDs: []string{"8001"}},
		},
		NeedsManualMapping: []UnmappedEntry{{Raw: "https://www.instagram.com/p/SYNTHETIC_/", Reason: "unknown account"}},
		Unmapped:           []UnmappedEntry{{Raw: "https://www.instagram.com/stories/example/notnumeric", Reason: "unclassified"}},
	}
}

func syntheticVerifiedIdentity() VerifiedIdentity {
	return VerifiedIdentity{
		LegacySourceKey: "x:demo", AccountID: "100200",
		PlatformUserID: "100200", SourceID: "source-example",
		PersonID: "person-example", BindingID: "binding-x",
		ProfileURL:  "https://x.com/demo",
		EvidenceRef: "operator-reviewed-record-001",
	}
}

func TestDurablePreviewWithNoVerifiedAccountsDoesNotGuessOrClaimDelivery(t *testing.T) {
	plan, err := PrepareDurablePlan(syntheticPrivateReview(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.ClassifiedIDs != 3 || plan.VerifiedIdentityIDs != 0 || plan.IdentityUnverifiedIDs != 3 ||
		plan.VerifiedIdentitySources != 0 || plan.UnverifiedIdentitySources != 2 ||
		plan.IndependentIGPosts != 1 || plan.NonNumericStoriesPending != 1 {
		t.Fatalf("wrong coverage: %+v", plan)
	}
	if len(plan.ProposedArchiveSeeds) != 0 || plan.DeliveryCompletedByReceipts != 0 ||
		plan.CutoverReady || plan.ArchiveImportApplied {
		t.Fatal("unverified review must not propose delivery-complete archive seeds or cutover")
	}
}

func TestDurableExplicitIdentityYieldsOnlyAcceptedUnverifiedArchiveSeeds(t *testing.T) {
	plan, err := PrepareDurablePlan(syntheticPrivateReview(), []VerifiedIdentity{syntheticVerifiedIdentity()})
	if err != nil {
		t.Fatal(err)
	}
	if plan.VerifiedIdentityIDs != 2 || plan.IdentityUnverifiedIDs != 1 ||
		len(plan.ProposedArchiveSeeds) != 2 || plan.CutoverReady || plan.DeliveryCompletedByReceipts != 0 {
		t.Fatalf("wrong partial mapping coverage: %+v", plan)
	}
	archive, err := collectors.NewArchiveStore(collectors.ArchiveConfig{Path: filepath.Join(t.TempDir(), "archive.json")})
	if err != nil {
		t.Fatal(err)
	}
	count, err := archive.ImportLegacySeeds(plan.ProposedArchiveSeeds)
	if err != nil || count != 2 {
		t.Fatalf("in isolated test archive import = %d, %v", count, err)
	}
	for _, candidate := range plan.ProposedArchiveSeeds {
		if candidate.Status != collectors.ArchiveLegacySeen || candidate.Post.Source.Account != "100200" ||
			candidate.Post.Kind != "legacy_seen_accepted_unverified" || candidate.Post.URL != "" {
			t.Fatalf("archive proposal invented receipt or identity: %#v", candidate)
		}
		persisted, found, err := archive.Get(candidate.Post.ExternalKey())
		if err != nil || !found || persisted.Status != collectors.ArchiveLegacySeen || persisted.TaskID != "" {
			t.Fatalf("persisted historical status incompatible: found=%v record=%#v err=%v", found, persisted, err)
		}
	}
}

func TestDurableCrosswalkRejectsIdentityGuessingAndCollisions(t *testing.T) {
	base := syntheticVerifiedIdentity()
	cases := []struct {
		name    string
		replace func(*VerifiedIdentity)
	}{
		{"missing_existing_account_key", func(m *VerifiedIdentity) { m.AccountID = "" }},
		{"missing_separate_platform_id", func(m *VerifiedIdentity) { m.PlatformUserID = "" }},
		{"non_numeric_platform_id", func(m *VerifiedIdentity) { m.PlatformUserID = "demo" }},
		{"missing_source_id", func(m *VerifiedIdentity) { m.SourceID = "" }},
		{"unknown_source", func(m *VerifiedIdentity) { m.LegacySourceKey = "x:unknown" }},
		{"no_person", func(m *VerifiedIdentity) { m.PersonID = "" }},
		{"no_binding", func(m *VerifiedIdentity) { m.BindingID = "" }},
		{"no_evidence", func(m *VerifiedIdentity) { m.EvidenceRef = "" }},
		{"other_profile_handle", func(m *VerifiedIdentity) { m.ProfileURL = "https://x.com/another" }},
		{"cross_site_profile", func(m *VerifiedIdentity) { m.ProfileURL = "https://instagram.com/demo" }},
		{"url_query", func(m *VerifiedIdentity) { m.ProfileURL += "?token=sensitive" }},
		{"url_userinfo", func(m *VerifiedIdentity) { m.ProfileURL = "https://user:pass@x.com/demo" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := base
			tc.replace(&m)
			if _, err := PrepareDurablePlan(syntheticPrivateReview(), []VerifiedIdentity{m}); err == nil {
				t.Fatal("mapping with weak/mismatched identity should fail closed")
			}
		})
	}
	if _, err := PrepareDurablePlan(syntheticPrivateReview(), []VerifiedIdentity{base, base}); err == nil {
		t.Fatal("duplicate crosswalk must fail")
	}
}

func TestDurableRejectsInvalidOrContradictoryReview(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*PrivateReview)
	}{
		{"null_version", func(r *PrivateReview) { r.FormatVersion = 0 }},
		{"wrong_sha", func(r *PrivateReview) { r.SourceSnapshotSHA256 = "invalid" }},
		{"duplicate_source", func(r *PrivateReview) { r.Sources = append(r.Sources, r.Sources[0]) }},
		{"wrong_prefix", func(r *PrivateReview) { r.Sources[0].SourceKey = "instagram:demo" }},
		{"repeated_id", func(r *PrivateReview) { r.Sources[0].SeenIDs = []string{"101", "101"} }},
		{"invalid_id", func(r *PrivateReview) { r.Sources[0].SeenIDs[0] = "../../other" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			review := syntheticPrivateReview()
			tc.mutate(&review)
			if _, err := PrepareDurablePlan(review, nil); err == nil {
				t.Fatal("malformed private input should block migration")
			}
		})
	}
}

func TestPrivateArchiveProposalNeverWritesIntoGitOrOverwrites(t *testing.T) {
	plan, err := PrepareDurablePlan(syntheticPrivateReview(), []VerifiedIdentity{syntheticVerifiedIdentity()})
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	git := filepath.Join(parent, "checkout")
	if err := os.MkdirAll(filepath.Join(git, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WritePrivateDurablePlan(plan, filepath.Join(git, "mapping-review.private.json"), filepath.Join(git, "private")); err == nil {
		t.Fatal("must reject candidate IDs inside Git")
	}
	dest := filepath.Join(parent, "private")
	if err := WritePrivateDurablePlan(plan, filepath.Join(parent, "mapping-review.private.json"), dest); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dest, "durable-review.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved DurablePlan
	if err := json.Unmarshal(raw, &saved); err != nil || len(saved.ProposedArchiveSeeds) != 2 {
		t.Fatal("private proposal not preserved")
	}
	if err := WritePrivateDurablePlan(plan, filepath.Join(parent, "mapping-review.private.json"), dest); err == nil {
		t.Fatal("must not overwrite prior private output")
	}
}

func TestDurablePlanUsesExistingHandleKeyNotVerifiedPlatformNumericID(t *testing.T) {
	review := syntheticPrivateReview()
	binding := ExistingBindingSnapshot{
		PersonID: "person-existing", BindingID: "binding-existing", SourceID: "source-existing",
		Platform: "x", AccountID: "demo", Handle: "@demo", RegisteredPlatform: "x",
		RegisteredAccountID: "demo", RegisteredURL: "https://x.com/demo",
	}
	verified := VerifiedIdentity{
		LegacySourceKey: "x:demo", AccountID: "demo", PlatformUserID: "987654321",
		PersonID: binding.PersonID, BindingID: binding.BindingID, SourceID: binding.SourceID,
		ProfileURL: binding.RegisteredURL, EvidenceRef: "operator-checked-provider-account-20261103",
	}
	plan, err := PrepareDurablePlanForExistingBindings(review, []ExistingBindingSnapshot{binding}, []VerifiedIdentity{verified})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.ProposedArchiveSeeds) != 2 || plan.VerifiedIdentityIDs != 2 ||
		plan.IdentityUnverifiedIDs != 1 || plan.DeliveryCompletedByReceipts != 0 || plan.CutoverReady {
		t.Fatalf("wrong offline plan: %+v", plan)
	}
	for _, seed := range plan.ProposedArchiveSeeds {
		if seed.Post.Source.Account != "demo" || seed.Status != collectors.ArchiveLegacySeen ||
			seed.Post.Source.Account == verified.PlatformUserID {
			t.Fatalf("Archive key was changed to platform ID or forged a successful delivery: %+v", seed)
		}
	}
	wrong := verified
	wrong.AccountID = verified.PlatformUserID
	if _, err := PrepareDurablePlanForExistingBindings(review, []ExistingBindingSnapshot{binding}, []VerifiedIdentity{wrong}); err == nil {
		t.Fatal("wrong numeric Archive key must not be accepted for a handle-backed runtime")
	}
	wrong = verified
	wrong.SourceID = "different-source"
	if _, err := PrepareDurablePlanForExistingBindings(review, []ExistingBindingSnapshot{binding}, []VerifiedIdentity{wrong}); err == nil {
		t.Fatal("verified platform account cannot attach to a different SourceID")
	}
	wrong = verified
	wrong.PlatformUserID = ""
	if _, err := PrepareDurablePlanForExistingBindings(review, []ExistingBindingSnapshot{binding}, []VerifiedIdentity{wrong}); err == nil {
		t.Fatal("local binding does not independently prove a platform ID")
	}
}
