package migration

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// ExistingBindingSnapshot contains only public identity attributes already
// stored in People and Source Registry. The caller must not expose the values
// in a public report or mistake them for externally verified account IDs.
type ExistingBindingSnapshot struct {
	PersonID            string `json:"person_id"`
	BindingID           string `json:"binding_id"`
	SourceID            string `json:"source_id"`
	Platform            string `json:"platform"`
	AccountID           string `json:"account_id"`
	Handle              string `json:"handle"`
	RegisteredPlatform  string `json:"registered_platform"`
	RegisteredAccountID string `json:"registered_account_id"`
	RegisteredURL       string `json:"registered_url"`
}

// ExistingBindingAudit is deliberately aggregate-only. A matching person
// binding proves only the local relationship, NOT ownership of an X/IG account.
// In particular, it must never populate a VerifiedIdentity automatically.
type ExistingBindingAudit struct {
	HistoricalSources       int `json:"historical_sources"`
	HistoricalContentIDs    int `json:"historical_content_ids"`
	UniquePeopleMatches     int `json:"unique_people_matches"`
	MatchedContentIDs       int `json:"matched_content_ids"`
	MissingPeopleBindings   int `json:"missing_people_bindings"`
	AmbiguousPeopleBindings int `json:"ambiguous_people_bindings"`
	// Backward-compatible JSON field: missing INTERNAL keys only, not
	// nonnumeric handle aliases already used in routing and Archive.
	MissingStableAccountIDs int `json:"missing_stable_account_ids"`
	// A nine-field local snapshot contains no independent platform ID
	// evidence even when AccountID happens to contain only digits.
	MissingVerifiedPlatformUserIDs int `json:"missing_verified_platform_user_ids"`
	// Count legacy duplicate handle bindings that were resolved by a UNIQUE
	// existing Source Registry attachment, not by guessing from a handle.
	RegistryResolvedDuplicateGroups int `json:"registry_resolved_duplicate_groups"`
	UnlinkedLegacyBindingsSkipped   int `json:"unlinked_legacy_bindings_skipped"`
	// Legacy AccountID may deliberately be a handle used as the routing key.
	// Count aliases separately instead of discarding an existing Person.
	HandleAliasBindings    int  `json:"handle_alias_bindings"`
	NumericAccountKeys     int  `json:"numeric_account_keys"`
	RegistryMismatches     int  `json:"registry_mismatches"`
	StructurallyConsistent int  `json:"structurally_consistent_sources"`
	ConsistentContentIDs   int  `json:"consistent_content_ids"`
	ExternallyVerified     int  `json:"externally_verified_sources"`
	CanAutomaticallyImport bool `json:"can_automatically_import"`
}

// ExistingBindingCandidate is a candidate relationship to an EXISTING
// Person/Binding/Registry record, not a new person and not external proof of
// a platform account. Keep these identifiers only in the restricted review
// directory, never in the public aggregate report or a migration commit.
type ExistingBindingCandidate struct {
	LegacySourceKey string `json:"legacy_source_key"`
	PersonID        string `json:"person_id"`
	BindingID       string `json:"binding_id"`
	SourceID        string `json:"source_id"`
	AccountID       string `json:"account_id"`
	AccountIDKind   string `json:"account_id_kind"`
	Handle          string `json:"handle"`
	ProfileURL      string `json:"profile_url"`
	ContentIDs      int    `json:"content_ids"`
	Status          string `json:"status"`
}

var legacyPublicHandle = regexp.MustCompile(`^[A-Za-z0-9_.]+$`)

func publicHandle(platform, locator string) (string, bool) {
	locator = strings.TrimSpace(locator)
	if locator == "" {
		return "", false
	}
	if strings.Contains(locator, "://") {
		u, err := url.Parse(locator)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.RawQuery != "" || u.Fragment != "" {
			return "", false
		}
		host := strings.ToLower(u.Hostname())
		switch platform {
		case "x":
			if host != "x.com" && host != "twitter.com" {
				return "", false
			}
		case "instagram":
			if host != "instagram.com" && host != "www.instagram.com" {
				return "", false
			}
		default:
			return "", false
		}
		locator = strings.Trim(u.Path, "/")
		if strings.Contains(locator, "/") {
			return "", false
		}
	} else {
		locator = strings.TrimPrefix(locator, "@")
	}
	if !legacyPublicHandle.MatchString(locator) {
		return "", false
	}
	return strings.ToLower(locator), true
}

// AuditExistingPeopleBindings matches historical handles to already-existing
// People bindings and Source Registry records, WITHOUT creating people or
// claiming the platform account ID was independently verified.
func AuditExistingPeopleBindings(review PrivateReview, bindings []ExistingBindingSnapshot) (ExistingBindingAudit, error) {
	audit, _, err := MatchExistingPeopleBindings(review, bindings)
	return audit, err
}

func existingRegistryBindingMatches(b ExistingBindingSnapshot, platform, historicalHandle string) bool {
	regHandle, urlOK := publicHandle(platform, b.RegisteredURL)
	return strings.TrimSpace(b.PersonID) != "" &&
		strings.TrimSpace(b.BindingID) != "" &&
		strings.TrimSpace(b.SourceID) != "" &&
		strings.TrimSpace(b.AccountID) != "" &&
		strings.EqualFold(strings.TrimSpace(b.RegisteredPlatform), platform) &&
		strings.TrimSpace(b.RegisteredAccountID) == strings.TrimSpace(b.AccountID) &&
		urlOK && regHandle == historicalHandle
}

// MatchExistingPeopleBindings uses the SAME matching loop as the public
// aggregate audit. The only private output is for unique, structurally
// consistent existing records; no candidate is a VerifiedIdentity.
func MatchExistingPeopleBindings(review PrivateReview, bindings []ExistingBindingSnapshot) (ExistingBindingAudit, []ExistingBindingCandidate, error) {
	var out ExistingBindingAudit
	if review.FormatVersion != 1 || !sha256Lower.MatchString(review.SourceSnapshotSHA256) {
		return out, nil, errors.New("private review metadata invalid")
	}
	var candidates []ExistingBindingCandidate
	seen := make(map[string]bool, len(review.Sources))
	for _, source := range review.Sources {
		if source.Platform != "x" && source.Platform != "instagram" {
			return ExistingBindingAudit{}, nil, errors.New("unsupported historical platform")
		}
		if seen[source.SourceKey] {
			return ExistingBindingAudit{}, nil, errors.New("duplicate historical source")
		}
		seen[source.SourceKey] = true
		keyParts := strings.SplitN(source.SourceKey, ":", 2)
		if len(keyParts) != 2 || keyParts[0] != source.Platform || len(source.SeenIDs) == 0 {
			return ExistingBindingAudit{}, nil, errors.New("historical source identity invalid")
		}
		oldHandle, valid := publicHandle(source.Platform, keyParts[1])
		if !valid {
			return ExistingBindingAudit{}, nil, errors.New("historical handle invalid")
		}
		out.HistoricalSources++
		out.HistoricalContentIDs += len(source.SeenIDs)

		var matches []ExistingBindingSnapshot
		for _, b := range bindings {
			if strings.ToLower(strings.TrimSpace(b.Platform)) != source.Platform {
				continue
			}
			handle, ok := publicHandle(source.Platform, b.Handle)
			if !ok && strings.TrimSpace(b.RegisteredURL) != "" {
				handle, ok = publicHandle(source.Platform, b.RegisteredURL)
			}
			if ok && handle == oldHandle {
				matches = append(matches, b)
			}
		}
		if len(matches) == 0 {
			out.MissingPeopleBindings++
			continue
		}
		if len(matches) > 1 {
			// Actual production config can retain both an old handle-only
			// binding and the same Person's canonical Source Registry binding.
			// Prefer the canonical one ONLY when exactly one is attached to
			// the existing Registry and every duplicate has the SAME person
			// and SAME internal Archive account key. Other collisions stay
			// blocked for manual reconciliation.
			var linked []ExistingBindingSnapshot
			sameOwnerAndKey := true
			for _, candidate := range matches {
				if candidate.PersonID != matches[0].PersonID ||
					!strings.EqualFold(strings.TrimSpace(candidate.AccountID), strings.TrimSpace(matches[0].AccountID)) {
					sameOwnerAndKey = false
				}
				if existingRegistryBindingMatches(candidate, source.Platform, oldHandle) {
					linked = append(linked, candidate)
				}
			}
			if !sameOwnerAndKey || len(linked) != 1 {
				out.AmbiguousPeopleBindings++
				continue
			}
			out.RegistryResolvedDuplicateGroups++
			out.UnlinkedLegacyBindingsSkipped += len(matches) - 1
			matches = linked
		}
		out.UniquePeopleMatches++
		out.MatchedContentIDs += len(source.SeenIDs)
		out.MissingVerifiedPlatformUserIDs++
		b := matches[0]
		accountID := strings.TrimSpace(b.AccountID)
		if accountID == "" {
			out.MissingStableAccountIDs++
			continue
		}
		// Numeric-looking keys cannot be treated as independently validated
		// platform user IDs either. Both shapes remain existing Archive keys.
		kind := "handle_alias"
		if stableNumericAccount.MatchString(accountID) {
			kind = "numeric_key_unverified"
			out.NumericAccountKeys++
		} else {
			out.HandleAliasBindings++
		}
		if !existingRegistryBindingMatches(b, source.Platform, oldHandle) {
			out.RegistryMismatches++
			continue
		}
		out.StructurallyConsistent++
		out.ConsistentContentIDs += len(source.SeenIDs)
		candidates = append(candidates, ExistingBindingCandidate{
			LegacySourceKey: source.SourceKey, PersonID: b.PersonID,
			BindingID: b.BindingID, SourceID: b.SourceID,
			AccountID: accountID, AccountIDKind: kind, Handle: oldHandle,
			ProfileURL: b.RegisteredURL, ContentIDs: len(source.SeenIDs),
			Status: "structural_candidate_external_identity_unverified",
		})
	}
	// Even complete local consistency cannot prove a public platform identity
	// has not been renamed or replaced. An independent evidence-based operator
	// crosswalk is still required before PrepareDurablePlan can import seeds.
	out.ExternallyVerified = 0
	out.CanAutomaticallyImport = false
	return out, candidates, nil
}
