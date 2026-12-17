package tasks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"gotobot/internal/media"
)

const MaxSourcePriority = 9

type TransferPriorities struct {
	Download []SourcePriorityRule `json:"download"`
	Upload   []Platform           `json:"upload"`
}

// LoadTransferPriorities reads the optional policy shared with recorders.
func LoadTransferPriorities(path string) (TransferPriorities, error) {
	var policy TransferPriorities
	if strings.TrimSpace(path) == "" {
		return policy, nil
	}
	data, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err != nil {
		return policy, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&policy); err != nil {
		return policy, err
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return policy, fmt.Errorf("transfer priority file must contain one JSON object")
	}
	for i, rule := range policy.Download {
		if rule.Priority < 0 || rule.Priority > MaxSourcePriority {
			return policy, fmt.Errorf("download rule %d: priority must be between 0 and %d", i+1, MaxSourcePriority)
		}
	}
	seen := make(map[Platform]bool, len(policy.Upload))
	for _, platform := range policy.Upload {
		switch platform {
		case PlatformBilibili, PlatformAcfun, PlatformTelegram, PlatformOpenList, "google_drive":
		default:
			return policy, fmt.Errorf("unknown upload priority platform %q", platform)
		}
		if seen[platform] {
			return policy, fmt.Errorf("duplicate upload priority platform %q", platform)
		}
		seen[platform] = true
	}
	return policy, nil
}

// SourcePriorityRule applies to queued work whose nonempty selectors all match.
// An omitted selector matches any value. Higher priorities run first.
type SourcePriorityRule struct {
	Site     string `json:"site,omitempty" yaml:"site"`
	Account  string `json:"account,omitempty" yaml:"account"`
	PersonID string `json:"person_id,omitempty" yaml:"person_id"`
	Priority int    `json:"priority" yaml:"priority"`
}

func MatchSourcePriority(rules []SourcePriorityRule, source RouteSource, personID string) int {
	source = source.Normalized()
	bestSpecificity := -1
	bestPriority := 0
	for _, rule := range rules {
		site, account, person := strings.TrimSpace(rule.Site), strings.TrimSpace(rule.Account), strings.TrimSpace(rule.PersonID)
		if (site != "" && !strings.EqualFold(site, source.Site)) ||
			(account != "" && !strings.EqualFold(account, source.Account)) ||
			(person != "" && person != personID) {
			continue
		}
		specificity := 0
		for _, selector := range []string{site, account, person} {
			if selector != "" {
				specificity++
			}
		}
		if specificity > bestSpecificity || (specificity == bestSpecificity && rule.Priority > bestPriority) {
			bestSpecificity = specificity
			bestPriority = rule.Priority
		}
	}
	return bestPriority
}

// PrioritizedDeliveryIndices orders targets without changing the frozen route.
// Dependencies still run first. Missing and cyclic dependencies are left for
// the normal delivery validation to handle.
func PrioritizedDeliveryIndices(deliveries []Delivery, platforms []Platform) []int {
	order := make([]int, 0, len(deliveries))
	if len(platforms) == 0 {
		for i := range deliveries {
			order = append(order, i)
		}
		return order
	}

	ranks := make(map[Platform]int, len(platforms))
	for i, platform := range platforms {
		ranks[platform] = i
	}
	indexByID := make(map[string]int, len(deliveries))
	for i, delivery := range deliveries {
		indexByID[delivery.TargetID] = i
	}
	chosen := make([]bool, len(deliveries))
	for len(order) < len(deliveries) {
		best, bestRank := -1, len(platforms)+1
		for i, delivery := range deliveries {
			if chosen[i] || !dependenciesOrdered(delivery.DependsOn, indexByID, chosen) {
				continue
			}
			rank, listed := ranks[delivery.Platform]
			if !listed {
				rank = len(platforms)
			}
			if rank < bestRank {
				best, bestRank = i, rank
			}
		}
		if best < 0 {
			for i := range deliveries {
				if !chosen[i] {
					order = append(order, i)
				}
			}
			break
		}
		chosen[best] = true
		order = append(order, best)
	}
	return order
}

func dependenciesOrdered(dependencies []string, indexByID map[string]int, chosen []bool) bool {
	for _, dependency := range dependencies {
		if index, ok := indexByID[dependency]; ok && !chosen[index] {
			return false
		}
	}
	return true
}
