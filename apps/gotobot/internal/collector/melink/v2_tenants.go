package melink

import (
	"fmt"
	"strings"
)

const (
	// V2ProtocolVersion selects the LINK 2.x Connect RPC implementation.
	V2ProtocolVersion = "v2"

	// DefaultV2GatewayURL is the shared LINK 2.x Connect RPC gateway.
	DefaultV2GatewayURL = "https://api.link.cosm.jp"

	// Tenant slugs from talk-vault-v2 tenants.py.
	TenantSlugNotEqualMe     = "not-equal-me"
	TenantSlugEqualLove      = "equal-love"
	TenantSlugNearlyEqualJoy = "nearly-equal-joy"

	// Canonical GotoRelay platform IDs for LINK services.
	ServiceMELink   = "melink"
	ServiceJOYLink  = "joylink"
	ServiceLOVELink = "lovelink"

	// Auth profile names from talk-vault-v2 auth/profile.py.
	V2ProfileAndroid = "android"
	V2ProfileWeb     = "web"
)

// NormalizeService maps raw platform names to canonical LINK service IDs.
func NormalizeService(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ServiceJOYLink:
		return ServiceJOYLink
	case ServiceLOVELink:
		return ServiceLOVELink
	default:
		return ServiceMELink
	}
}

// V2Tenant describes one LINK 2.x brand tenant. All three share the same
// gateway but maintain strictly isolated sessions, tokens, and storage keys.
type V2Tenant struct {
	Slug        string
	DisplayName string
	Aliases     []string
}

var v2Tenants = []V2Tenant{
	{
		Slug:        TenantSlugNotEqualMe,
		DisplayName: "≠ME LINK",
		Aliases:     []string{"not-equal-me", "notequalme", "nme", "link", ServiceMELink},
	},
	{
		Slug:        TenantSlugEqualLove,
		DisplayName: "＝LOVE LINK",
		Aliases:     []string{"equal-love", "equallove", "love", ServiceLOVELink},
	},
	{
		Slug:        TenantSlugNearlyEqualJoy,
		DisplayName: "≒JOY LINK",
		Aliases:     []string{"nearly-equal-joy", "nearlyequaljoy", "joy", ServiceJOYLink},
	},
}

// NormalizeV2Tenant resolves a slug or alias to its canonical V2Tenant.
// It never guesses or falls back to a different tenant.
func NormalizeV2Tenant(raw string) (V2Tenant, error) {
	key := strings.ToLower(strings.TrimSpace(raw))
	if key == "" {
		return V2Tenant{}, fmt.Errorf("LINK v2 tenant slug is required")
	}
	for _, tenant := range v2Tenants {
		if key == tenant.Slug {
			return tenant, nil
		}
		for _, alias := range tenant.Aliases {
			if key == alias {
				return tenant, nil
			}
		}
	}
	return V2Tenant{}, fmt.Errorf("unknown LINK v2 tenant %q", raw)
}

// TenantForService maps a GotoRelay source platform to its actual LINK 2.x tenant:
//   - melink   -> not-equal-me     (≠ME LINK)
//   - joylink  -> nearly-equal-joy (≒JOY LINK)
//   - lovelink -> equal-love       (＝LOVE LINK)
// Do not merge any two tenants or derive one tenant from legacy v1 default URLs.
func TenantForService(service string) (V2Tenant, error) {
	switch strings.ToLower(strings.TrimSpace(service)) {
	case ServiceMELink:
		return NormalizeV2Tenant(TenantSlugNotEqualMe)
	case ServiceJOYLink:
		return NormalizeV2Tenant(TenantSlugNearlyEqualJoy)
	case ServiceLOVELink:
		return NormalizeV2Tenant(TenantSlugEqualLove)
	default:
		return V2Tenant{}, fmt.Errorf("unsupported GotoRelay LINK service %q", service)
	}
}

// NormalizeProtocolVersion validates the per-source protocol setting.
// Only LINK 2.x (v2) is supported; empty defaults to v2.
func NormalizeProtocolVersion(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", V2ProtocolVersion:
		return V2ProtocolVersion, nil
	default:
		return "", fmt.Errorf("unsupported LINK protocol_version %q (only v2 is supported)", raw)
	}
}

// V2AuthProfile captures client metadata sent on LINK 2.x RPC calls.
// It intentionally does not forge App Check, Play Integrity, device UUIDs,
// or x-request-verification-key headers.
type V2AuthProfile struct {
	Name                   string
	ClientType             ClientType
	Platform               Platform
	ClientHeader           string
	AppVersion             string
	LoginIncludesTenant    bool
	AuthBaseURL            string
	BackendBaseURL         string
	Available              bool
	UnavailableDescription string
}

// ResolveV2AuthProfile returns the verified Android fan-app profile or an error
// for unavailable/unknown profiles.
func ResolveV2AuthProfile(name string) (V2AuthProfile, error) {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		key = V2ProfileAndroid
	}
	switch key {
	case V2ProfileAndroid:
		return V2AuthProfile{
			Name:                V2ProfileAndroid,
			ClientType:          ClientTypeFanApp,
			Platform:            PlatformAndroid,
			ClientHeader:        "app=fan; platform=android",
			AppVersion:          "2.0.1",
			LoginIncludesTenant: true,
			AuthBaseURL:         DefaultV2GatewayURL,
			BackendBaseURL:      DefaultV2GatewayURL,
			Available:           true,
		}, nil
	case V2ProfileWeb:
		return V2AuthProfile{
			Name:                   V2ProfileWeb,
			ClientType:             ClientTypeWeb,
			Platform:               PlatformWeb,
			ClientHeader:           "app=fan; platform=web",
			AppVersion:             "2.0.1",
			LoginIncludesTenant:    true,
			AuthBaseURL:            DefaultV2GatewayURL,
			BackendBaseURL:         DefaultV2GatewayURL,
			Available:              false,
			UnavailableDescription: "LINK v2 web login profile is currently unavailable (HTTP 503)",
		}, nil
	default:
		return V2AuthProfile{}, fmt.Errorf("unknown LINK v2 auth profile %q", name)
	}
}
