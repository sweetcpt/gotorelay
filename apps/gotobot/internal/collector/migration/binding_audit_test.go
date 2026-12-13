package migration

import (
	"strings"
	"testing"
)

func testExistingBindingReview() PrivateReview {
	return PrivateReview{
		FormatVersion:        1,
		SourceSnapshotSHA256: strings.Repeat("a", 64),
		Sources:              []SourceSeed{{Platform: "x", SourceKey: "x:example", SeenIDs: []string{"100", "200"}}},
	}
}

func testExistingBinding() ExistingBindingSnapshot {
	return ExistingBindingSnapshot{
		PersonID: "person-1", BindingID: "binding-1", SourceID: "source-1",
		Platform: "x", AccountID: "12345678", Handle: "@Example",
		RegisteredPlatform: "x", RegisteredAccountID: "12345678", RegisteredURL: "https://x.com/example",
	}
}

func TestExistingPeopleBindingIsReusedButCannotProvePlatformAccountOwnership(t *testing.T) {
	audit, err := AuditExistingPeopleBindings(testExistingBindingReview(), []ExistingBindingSnapshot{testExistingBinding()})
	if err != nil {
		t.Fatal(err)
	}
	if audit.HistoricalSources != 1 || audit.HistoricalContentIDs != 2 ||
		audit.UniquePeopleMatches != 1 || audit.MatchedContentIDs != 2 ||
		audit.StructurallyConsistent != 1 || audit.ConsistentContentIDs != 2 {
		t.Fatalf("structurally valid configured identity not recognized: %+v", audit)
	}
	if audit.ExternallyVerified != 0 || audit.CanAutomaticallyImport {
		t.Fatalf("existing bindings must not be declared independently verified: %+v", audit)
	}
}

func TestExistingPeopleBindingAuditDistinguishesMissingStableIDAndConflict(t *testing.T) {
	base := testExistingBinding()
	t.Run("old handle is existing routing identity, not numeric platform identity", func(t *testing.T) {
		base.AccountID = "example"
		base.RegisteredAccountID = "example"
		audit, err := AuditExistingPeopleBindings(testExistingBindingReview(), []ExistingBindingSnapshot{base})
		if err != nil {
			t.Fatal(err)
		}
		if audit.UniquePeopleMatches != 1 || audit.MissingStableAccountIDs != 0 ||
			audit.HandleAliasBindings != 1 || audit.StructurallyConsistent != 1 ||
			audit.ExternallyVerified != 0 || audit.MissingVerifiedPlatformUserIDs != 1 ||
			audit.CanAutomaticallyImport {
			t.Fatalf("existing handle alias incorrectly discarded or declared verified: %+v", audit)
		}
	})
	t.Run("different registry identity", func(t *testing.T) {
		b := testExistingBinding()
		b.RegisteredAccountID = "999"
		audit, err := AuditExistingPeopleBindings(testExistingBindingReview(), []ExistingBindingSnapshot{b})
		if err != nil {
			t.Fatal(err)
		}
		if audit.RegistryMismatches != 1 || audit.StructurallyConsistent != 0 {
			t.Fatalf("registry conflict misclassified: %+v", audit)
		}
	})
	t.Run("two bindings not guessed", func(t *testing.T) {
		b := testExistingBinding()
		b.BindingID = "binding-2"
		audit, err := AuditExistingPeopleBindings(testExistingBindingReview(), []ExistingBindingSnapshot{testExistingBinding(), b})
		if err != nil {
			t.Fatal(err)
		}
		if audit.AmbiguousPeopleBindings != 1 || audit.StructurallyConsistent != 0 {
			t.Fatalf("ambiguous person binding was guessed: %+v", audit)
		}
	})
	t.Run("missing existing binding", func(t *testing.T) {
		audit, err := AuditExistingPeopleBindings(testExistingBindingReview(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if audit.MissingPeopleBindings != 1 || audit.UniquePeopleMatches != 0 {
			t.Fatalf("missing existing binding misclassified: %+v", audit)
		}
	})
}

func TestExistingPeopleBindingAuditRejectsUnsafeProfileLocators(t *testing.T) {
	for _, profile := range []string{"https://evil.example/example", "https://x.com/example?next=1", "https://x.com/a/b", "https://example:token@x.com/example"} {
		b := testExistingBinding()
		b.RegisteredURL = profile
		audit, err := AuditExistingPeopleBindings(testExistingBindingReview(), []ExistingBindingSnapshot{b})
		if err != nil {
			t.Fatal(err)
		}
		if audit.StructurallyConsistent != 0 || audit.RegistryMismatches != 1 {
			t.Fatalf("untrusted profile accepted as match: %+v", audit)
		}
	}
}

func TestExistingPeopleCandidateReusesIdsWithoutProvingDelivery(t *testing.T) {
	audit, candidates, err := MatchExistingPeopleBindings(testExistingBindingReview(), []ExistingBindingSnapshot{testExistingBinding()})
	if err != nil {
		t.Fatal(err)
	}
	if audit.StructurallyConsistent != 1 || audit.ExternallyVerified != 0 || audit.CanAutomaticallyImport {
		t.Fatalf("unexpected audit: %+v", audit)
	}
	if len(candidates) != 1 {
		t.Fatalf("candidate count %d, want 1", len(candidates))
	}
	candidate := candidates[0]
	if candidate.PersonID != "person-1" || candidate.BindingID != "binding-1" ||
		candidate.SourceID != "source-1" || candidate.AccountID != "12345678" ||
		candidate.ContentIDs != 2 || candidate.Status != "structural_candidate_external_identity_unverified" {
		t.Fatalf("candidate identity not reused safely: %+v", candidate)
	}
	// Candidate contains no content IDs and no declaration of external proof.
	if audit.MatchedContentIDs != candidate.ContentIDs {
		t.Fatal("private candidate count does not match aggregate audit")
	}
}

func TestExistingPeopleCandidatesRejectConflictsInsteadOfGuessing(t *testing.T) {
	weak := testExistingBinding()
	weak.AccountID = "example" // if Registry is still different, reject
	dup := testExistingBinding()
	dup.BindingID = "another-binding"
	for _, bindings := range [][]ExistingBindingSnapshot{
		{weak},
		{testExistingBinding(), dup},
		nil,
	} {
		_, candidates, err := MatchExistingPeopleBindings(testExistingBindingReview(), bindings)
		if err != nil || len(candidates) != 0 {
			t.Fatalf("weak/duplicate/unmatched identities must not propose candidates: %+v %v", candidates, err)
		}
	}
}

func TestExistingHandleAliasReusedWithoutChangingRoutingKey(t *testing.T) {
	binding := testExistingBinding()
	binding.AccountID = "example"
	binding.RegisteredAccountID = "example"
	audit, candidates, err := MatchExistingPeopleBindings(testExistingBindingReview(), []ExistingBindingSnapshot{binding})
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || audit.StructurallyConsistent != 1 ||
		candidates[0].AccountID != "example" || candidates[0].AccountIDKind != "handle_alias" ||
		candidates[0].Status != "structural_candidate_external_identity_unverified" ||
		candidates[0].PersonID != binding.PersonID || candidates[0].SourceID != binding.SourceID {
		t.Fatalf("legacy routing key and existing binding must be preserved: %+v %#v", audit, candidates)
	}
	if audit.ExternallyVerified != 0 || audit.CanAutomaticallyImport {
		t.Fatal("handle match alone is not proof of ownership")
	}
}

// Mirrors the discovered production SHAPE without storing any real identity:
// two matching handles belong to one Person and one Archive AccountID, but
// only the newer binding has a matching Source Registry attachment.
func TestExistingPeopleMatchesCanonicalRegistryOverUnlinkedDuplicate(t *testing.T) {
	canonical := testExistingBinding()
	canonical.AccountID = "example"
	canonical.RegisteredAccountID = "example"
	legacy := canonical
	legacy.BindingID = "unlinked-legacy-binding"
	legacy.SourceID = ""
	legacy.RegisteredPlatform = ""
	legacy.RegisteredAccountID = ""
	legacy.RegisteredURL = ""
	audit, candidates, err := MatchExistingPeopleBindings(
		testExistingBindingReview(), []ExistingBindingSnapshot{legacy, canonical})
	if err != nil {
		t.Fatal(err)
	}
	if audit.UniquePeopleMatches != 1 || audit.StructurallyConsistent != 1 ||
		audit.AmbiguousPeopleBindings != 0 ||
		audit.RegistryResolvedDuplicateGroups != 1 ||
		audit.UnlinkedLegacyBindingsSkipped != 1 ||
		audit.MatchedContentIDs != 2 || audit.ExternallyVerified != 0 ||
		len(candidates) != 1 || candidates[0].BindingID != canonical.BindingID ||
		candidates[0].SourceID != canonical.SourceID || candidates[0].AccountID != canonical.AccountID ||
		candidates[0].Status != "structural_candidate_external_identity_unverified" {
		t.Fatalf("canonical existing registry binding not selected safely: audit=%+v candidates=%+v", audit, candidates)
	}
	for name, mutate := range map[string]func(*ExistingBindingSnapshot){
		"different_person":      func(b *ExistingBindingSnapshot) { b.PersonID = "different-person" },
		"different_account_key": func(b *ExistingBindingSnapshot) { b.AccountID = "different-account" },
		"second_linked_registry": func(b *ExistingBindingSnapshot) {
			b.SourceID = "another-source"
			b.RegisteredPlatform = canonical.RegisteredPlatform
			b.RegisteredAccountID = canonical.RegisteredAccountID
			b.RegisteredURL = canonical.RegisteredURL
		},
	} {
		t.Run(name, func(t *testing.T) {
			conflicting := legacy
			mutate(&conflicting)
			audit, candidates, err := MatchExistingPeopleBindings(
				testExistingBindingReview(), []ExistingBindingSnapshot{canonical, conflicting})
			if err != nil {
				t.Fatal(err)
			}
			if audit.AmbiguousPeopleBindings != 1 || audit.RegistryResolvedDuplicateGroups != 0 ||
				audit.StructurallyConsistent != 0 || len(candidates) != 0 {
				t.Fatalf("actual conflict must not be guessed: audit=%+v candidates=%+v", audit, candidates)
			}
		})
	}
}
