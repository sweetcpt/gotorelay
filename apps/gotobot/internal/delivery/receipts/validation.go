// Package receipts contains shared, platform-specific evidence checks.
package receipts

import (
	"regexp"
	"strings"
)

var bvid = regexp.MustCompile(`^BV[0-9A-Za-z]{10}$`)

func ValidBVID(id string) bool { return bvid.MatchString(id) }

func AcceptedBilibiliState(state string) bool {
	switch state {
	case "0", "1", "-1", "-6", "-7", "-8", "-9", "-10", "-13", "-15", "-30", "-40":
		return true
	default:
		return false
	}
}

func OpenListStrength(id, state string, verified bool) string {
	if strings.TrimSpace(id) == "" || !verified {
		return "unverified"
	}
	state = strings.TrimSpace(state)
	switch {
	case state == "verified" || strings.HasPrefix(state, "verified:hash"):
		return "hash"
	case state == "verified:range_sample":
		return "range_sample"
	case state == "verified:size_only":
		return "size_only"
	default:
		return "unverified"
	}
}
