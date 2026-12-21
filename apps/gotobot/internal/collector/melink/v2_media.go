package melink

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
	"time"
)

// RedactedURL holds a signed media URL strictly in memory.
// Formatting, logging, or JSON-marshaling it never emits the raw URL.
type RedactedURL struct {
	raw string
}

// NewRedactedURL wraps a URL string only if it uses HTTPS with a non-empty host.
func NewRedactedURL(raw string) (RedactedURL, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return RedactedURL{}, false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" || parsed.User != nil {
		return RedactedURL{}, false
	}
	return RedactedURL{raw: trimmed}, true
}

// Reveal returns the in-memory HTTPS URL for an active download attempt only.
func (u RedactedURL) Reveal() string { return u.raw }

func (u RedactedURL) IsValid() bool     { return u.raw != "" }
func (u RedactedURL) String() string    { return "[redacted-signed-url]" }
func (u RedactedURL) GoString() string  { return "RedactedURL{[redacted]}" }
func (u RedactedURL) MarshalJSON() ([]byte, error) {
	return json.Marshal("")
}

// VariantPriority matches talk-vault-v2 api/media.py:
// ORIGINAL (0) > HIGH (1) > DISPLAY (2) > STILL (3) > THUMBNAIL (4) > UNSPECIFIED (5).
func VariantPriority(v MediaVariant) int {
	switch v {
	case VariantOriginal:
		return 0
	case VariantHigh:
		return 1
	case VariantDisplay:
		return 2
	case VariantStill:
		return 3
	case VariantThumbnail:
		return 4
	default:
		return 5
	}
}

// VariantName returns a stable lowercase label for metadata and audit logs.
func VariantName(v MediaVariant) string {
	switch v {
	case VariantOriginal:
		return "original"
	case VariantHigh:
		return "high"
	case VariantDisplay:
		return "display"
	case VariantStill:
		return "still"
	case VariantThumbnail:
		return "thumbnail"
	default:
		return "unspecified"
	}
}

// MediaTypeName returns a stable lowercase label matching GotoRelay conventions.
func MediaTypeName(t MediaType) string {
	switch t {
	case MediaTypeImage:
		return "image"
	case MediaTypeVideo:
		return "video"
	case MediaTypeAudio:
		return "audio"
	case MediaTypeArchive:
		return "archive"
	case MediaTypeLottie:
		return "lottie"
	default:
		return "unknown"
	}
}

// SelectedMedia captures the best variant chosen for a LINK 2.x AssetRef.
// Degraded and MetadataOnly are surfaced explicitly so callers never record
// a fallback or missing URL as a successful original download.
type SelectedMedia struct {
	AssetUUID    string
	MediaType    MediaType
	Variant      MediaVariant
	URL          RedactedURL
	URLExpiresAt time.Time
	MimeType     string
	ByteSize     int64
	WidthPX      int32
	HeightPX     int32
	DurationMS   int32
	Degraded     bool // true when selected variant is not ORIGINAL
	MetadataOnly bool // true when no usable HTTPS URL was available
}

// SelectBestVariant chooses the highest-fidelity variant independent of slice order.
// Tie-breaks mirror talk-vault-v2: has URL, larger byte size, non-empty mime type,
// later expiry, and sha256(url).
func SelectBestVariant(asset AssetRef) SelectedMedia {
	result := SelectedMedia{
		AssetUUID:    strings.TrimSpace(asset.AssetUUID),
		MediaType:    asset.MediaType,
		WidthPX:      asset.WidthPX,
		HeightPX:     asset.HeightPX,
		DurationMS:   asset.DurationMS,
		MetadataOnly: true,
	}
	if len(asset.Variants) == 0 {
		result.Degraded = true
		return result
	}
	type candidate struct {
		variant   VariantRef
		url       RedactedURL
		hasURL    bool
		urlDigest string
	}
	cands := make([]candidate, 0, len(asset.Variants))
	for _, v := range asset.Variants {
		ru, ok := NewRedactedURL(v.Ref.URL)
		digest := ""
		if ok {
			sum := sha256.Sum256([]byte(ru.Reveal()))
			digest = hex.EncodeToString(sum[:])
		}
		cands = append(cands, candidate{
			variant:   v,
			url:       ru,
			hasURL:    ok,
			urlDigest: digest,
		})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.hasURL != b.hasURL {
			return a.hasURL
		}
		pa, pb := VariantPriority(a.variant.Variant), VariantPriority(b.variant.Variant)
		if pa != pb {
			return pa < pb
		}
		if a.variant.ByteSize != b.variant.ByteSize {
			return a.variant.ByteSize > b.variant.ByteSize
		}
		ma, mb := strings.TrimSpace(a.variant.MimeType) != "", strings.TrimSpace(b.variant.MimeType) != ""
		if ma != mb {
			return ma
		}
		if !a.variant.Ref.URLExpiresAt.Equal(b.variant.Ref.URLExpiresAt) {
			return a.variant.Ref.URLExpiresAt.After(b.variant.Ref.URLExpiresAt)
		}
		return a.urlDigest < b.urlDigest
	})
	best := cands[0]
	result.Variant = best.variant.Variant
	result.MimeType = strings.TrimSpace(best.variant.MimeType)
	result.ByteSize = best.variant.ByteSize
	result.URLExpiresAt = best.variant.Ref.URLExpiresAt
	if best.variant.Ref.WidthPX > 0 {
		result.WidthPX = best.variant.Ref.WidthPX
	}
	if best.variant.Ref.HeightPX > 0 {
		result.HeightPX = best.variant.Ref.HeightPX
	}
	result.URL = best.url
	result.MetadataOnly = !best.hasURL
	result.Degraded = best.variant.Variant != VariantOriginal || !best.hasURL
	return result
}
