// Package joylink is a compatibility facade over the shared LINK response and
// pagination implementation. JOY keeps its own endpoints, app identity, tokens,
// device state and artist/group identity; only the request/response machinery is
// reused.
package joylink

import (
	"net/http"
	"time"

	"gotobot/internal/collector"
	"gotobot/internal/collector/melink"
)

type Collector = melink.SourceCollector
type TokenPair = melink.TokenPair
type TokenSaver = melink.TokenSaver

type Config struct {
	AccountID              string
	RoomIDs                []string
	APIBaseURL             string
	AuthBaseURL            string
	BaseURL                string
	RefreshPath            string
	TalkRoomPath           string
	ChatPathTemplate       string
	UserAgent              string
	AccessToken            string
	RefreshToken           string
	Token                  string
	DeviceUUID             string
	RequestVerificationKey string
	ArtistGroupUUID        string
	HTTPClient             *http.Client
	MinInterval            time.Duration
	Jitter                 time.Duration
	MaxRequestsPerRun      int
	MaxResponseBytes       int64
	MaxRequestAttempts     int
	RequestRetryPolicy     collectors.RetryPolicy
	SaveTokens             TokenSaver
	MaxPages               int
	PageSize               int
}

func NewCollector(cfg Config) (*Collector, error) {
	apiBase := cfg.APIBaseURL
	if apiBase == "" {
		apiBase = cfg.BaseURL
	}
	accessToken := cfg.AccessToken
	if accessToken == "" {
		accessToken = cfg.Token
	}
	client, err := melink.NewClient(melink.Config{
		Service:                melink.ServiceJOYLink,
		APIBaseURL:             apiBase,
		AuthBaseURL:            cfg.AuthBaseURL,
		RefreshPath:            cfg.RefreshPath,
		TalkRoomPath:           cfg.TalkRoomPath,
		ChatPathTemplate:       cfg.ChatPathTemplate,
		UserAgent:              cfg.UserAgent,
		HTTPClient:             cfg.HTTPClient,
		AccessToken:            accessToken,
		RefreshToken:           cfg.RefreshToken,
		DeviceUUID:             cfg.DeviceUUID,
		RequestVerificationKey: cfg.RequestVerificationKey,
		ArtistGroupUUID:        cfg.ArtistGroupUUID,
		MinInterval:            cfg.MinInterval,
		Jitter:                 cfg.Jitter,
		MaxRequestsPerRun:      cfg.MaxRequestsPerRun,
		MaxResponseBytes:       cfg.MaxResponseBytes,
		MaxRequestAttempts:     cfg.MaxRequestAttempts,
		RequestRetryPolicy:     cfg.RequestRetryPolicy,
		SaveTokens:             cfg.SaveTokens,
	})
	if err != nil {
		return nil, err
	}
	return melink.NewCollector(melink.CollectorConfig{
		Platform:  melink.ServiceJOYLink,
		AccountID: cfg.AccountID,
		Client:    client,
		RoomIDs:   cfg.RoomIDs,
		MaxPages:  cfg.MaxPages,
		PageSize:  cfg.PageSize,
	})
}
