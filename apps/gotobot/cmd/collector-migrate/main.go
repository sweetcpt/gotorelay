// Command collector-migrate is the offline Phase 5 migration dry-run.
//
// It reads a COPY of the legacy idol-monitor seen journal, translates every
// entry into Go-collector cursor seeds, and writes a report plus seed files
// into a fresh output directory. It never touches the live collector state,
// the runtime configuration, or any production data. Applying the seeds and
// enabling the sources in collector_sources is a separate, explicitly
// authorized production step.
//
// Usage:
//
//	collector-migrate -journal <path> [-out <dir>]
//
// Without -out the tool runs as a pure dry-run and prints the plan.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"gotobot/internal/collector/migration"

	"gotobot/internal/media"
)

func main() {
	journalPath := flag.String("journal", "", "path to a copy of the legacy seen journal (JSON string array)")
	outDir := flag.String("out", "", "fresh output directory for the migration report and cursor seeds (optional)")
	reviewPath := flag.String("review", "", "existing private mapping-review JSON; no production access")
	bindingsPath := flag.String("bindings", "", "authorized private People/Binding/Registry identity snapshot for existing binding audit")
	identitiesPath := flag.String("identities", "", "explicit reviewed identity mapping JSON; never inferred")
	privateOut := flag.String("private-out", "", "fresh Git-external output for private archive proposal")
	flag.Parse()
	if *reviewPath != "" {
		if *journalPath != "" || *outDir != "" ||
			(*privateOut != "" && *identitiesPath == "" && *bindingsPath == "") ||
			(*identitiesPath != "" && *bindingsPath == "") {
			fmt.Fprintln(os.Stderr, "invalid private migration mode")
			os.Exit(2)
		}
		data, err := media.ReadBoundedFile(*reviewPath, media.MaxMetadataFileBytes)
		if err != nil {
			fmt.Fprintln(os.Stderr, "private review unavailable")
			os.Exit(1)
		}
		review, err := migration.ReadPrivateReview(data)
		if err != nil {
			fmt.Fprintln(os.Stderr, "private review invalid")
			os.Exit(1)
		}
		var bindings []migration.ExistingBindingSnapshot
		if *bindingsPath != "" {
			if !filepath.IsAbs(*reviewPath) || !filepath.IsAbs(*bindingsPath) ||
				filepath.Dir(filepath.Clean(*reviewPath)) != filepath.Dir(filepath.Clean(*bindingsPath)) {
				fmt.Fprintln(os.Stderr, "binding snapshot must reside in the same restricted directory")
				os.Exit(2)
			}
			raw, readErr := media.ReadBoundedFile(*bindingsPath, media.MaxMetadataFileBytes)
			if readErr != nil || json.Unmarshal(raw, &bindings) != nil || bindings == nil {
				fmt.Fprintln(os.Stderr, "authorized binding snapshot unavailable or invalid")
				os.Exit(1)
			}
			if *identitiesPath == "" {
				audit, candidates, auditErr := migration.MatchExistingPeopleBindings(review, bindings)
				if auditErr != nil {
					fmt.Fprintln(os.Stderr, "binding audit validation failed; nothing written")
					os.Exit(1)
				}
				if *privateOut != "" {
					if err := migration.WritePrivateBindingCandidates(*reviewPath, *privateOut, candidates); err != nil {
						fmt.Fprintln(os.Stderr, "private binding candidate proposal cannot be written")
						os.Exit(1)
					}
				}
				_ = json.NewEncoder(os.Stdout).Encode(audit)
				return
			}
		}
		var identities []migration.VerifiedIdentity
		if *identitiesPath != "" {
			if !filepath.IsAbs(*reviewPath) || !filepath.IsAbs(*identitiesPath) ||
				filepath.Dir(filepath.Clean(*reviewPath)) != filepath.Dir(filepath.Clean(*identitiesPath)) {
				fmt.Fprintln(os.Stderr, "verified crosswalk must reside in the same restricted directory")
				os.Exit(2)
			}
			raw, readErr := media.ReadBoundedFile(*identitiesPath, media.MaxMetadataFileBytes)
			if readErr != nil || json.Unmarshal(raw, &identities) != nil || identities == nil {
				fmt.Fprintln(os.Stderr, "identity crosswalk malformed or unavailable")
				os.Exit(1)
			}
		}
		var plan migration.DurablePlan
		if *identitiesPath != "" {
			plan, err = migration.PrepareDurablePlanForExistingBindings(review, bindings, identities)
		} else {
			plan, err = migration.PrepareDurablePlan(review, nil)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "identity validation failed; nothing written")
			os.Exit(1)
		}
		if *privateOut != "" {
			if err := migration.WritePrivateDurablePlan(plan, *reviewPath, *privateOut); err != nil {
				fmt.Fprintln(os.Stderr, "private proposal cannot be written")
				os.Exit(1)
			}
		}
		// Aggregate only. Do not print private URLs, handles or IDs.
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"classified_ids":                 plan.ClassifiedIDs,
			"verified_identity_ids":          plan.VerifiedIdentityIDs,
			"identity_unverified_ids":        plan.IdentityUnverifiedIDs,
			"verified_identity_sources":      plan.VerifiedIdentitySources,
			"unverified_identity_sources":    plan.UnverifiedIdentitySources,
			"independent_ig_posts":           plan.IndependentIGPosts,
			"non_numeric_stories_pending":    plan.NonNumericStoriesPending,
			"delivery_completed_by_receipts": plan.DeliveryCompletedByReceipts,
			"archive_import_applied":         plan.ArchiveImportApplied,
			"cutover_ready":                  plan.CutoverReady,
		})
		return
	}
	if *identitiesPath != "" || *bindingsPath != "" || *privateOut != "" {
		fmt.Fprintln(os.Stderr, "identity options require -review")
		os.Exit(2)
	}

	if *journalPath == "" {
		fmt.Fprintln(os.Stderr, "usage: collector-migrate -journal <path> [-out <dir>]")
		os.Exit(2)
	}
	data, err := media.ReadBoundedFile(*journalPath, media.MaxMetadataFileBytes)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read journal: %v\n", err)
		os.Exit(1)
	}
	entries, err := migration.ParseSeenJournal(data)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
	plan := migration.BuildPlan(entries)
	if *outDir != "" {
		if err := migration.WriteSeeds(plan, *outDir); err != nil {
			fmt.Fprintf(os.Stderr, "write seeds: %v\n", err)
			os.Exit(1)
		}
		// Human-readable status goes to stderr so stdout stays pure JSON.
		fmt.Fprintf(os.Stderr, "seeds written to %s (plan.json + seeds/*.json); nothing else was touched\n", *outDir)
	}
	encoded, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "encode plan: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(string(encoded))
}
