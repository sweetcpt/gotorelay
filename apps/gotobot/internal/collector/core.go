package collectors

import (
	"strings"
	"time"
)

// SourceIdentity is the stable identity used to route and deduplicate source content.
// It deliberately contains no credentials or request-specific data.
type SourceIdentity struct {
	Platform  string `json:"platform"`
	Account   string `json:"account"`
	ContentID string `json:"content_id"`
}

func (s SourceIdentity) Normalized() SourceIdentity {
	s.Platform = normalizeIdentityPart(s.Platform)
	s.Account = normalizeIdentityPart(strings.TrimPrefix(s.Account, "@"))
	s.ContentID = normalizeIdentityPart(s.ContentID)
	return s
}

// CollectedPost is the platform-neutral result produced by a source collector.
// Delivery state is intentionally absent; it belongs to the task ledger.
type CollectedPost struct {
	Source         SourceIdentity    `json:"source"`
	Kind           string            `json:"kind,omitempty"`
	Author         string            `json:"author,omitempty"`
	Text           string            `json:"text,omitempty"`
	TranslatedText string            `json:"translated_text,omitempty"`
	URL            string            `json:"url,omitempty"`
	PublishedAt    time.Time         `json:"published_at,omitempty"`
	Media          []MediaCandidate  `json:"media,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	DiscoveredAt   time.Time         `json:"discovered_at"`
}

// MediaCandidate describes one source media item before it becomes a managed artifact.
type MediaCandidate struct {
	ID                string `json:"id,omitempty"`
	Type              string `json:"type,omitempty"`
	URL               string `json:"url,omitempty"`
	AltText           string `json:"alt_text,omitempty"`
	TranslatedAltText string `json:"translated_alt_text,omitempty"`
	LocalPath         string `json:"local_path,omitempty"`
	Fingerprint       string `json:"fingerprint,omitempty"`
	Size              int64  `json:"size,omitempty"`
}

func (p CollectedPost) ExternalKey() string {
	s := p.Source.Normalized()
	if s.Platform == "" || s.Account == "" || s.ContentID == "" {
		return ""
	}
	return strings.Join([]string{s.Platform, s.Account, s.ContentID}, ":")
}

func normalizeIdentityPart(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}
