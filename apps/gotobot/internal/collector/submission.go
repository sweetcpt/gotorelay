package collectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/socialcaption"
)

type RecordSubmitter interface {
	Submit(context.Context, tasks.Record) (tasks.Record, bool, error)
}

var ErrNoRoute = errors.New("collected post has no configured delivery route")

type PostSubmitter struct {
	planner tasks.Planner
	sink    RecordSubmitter
}

func NewPostSubmitter(planner tasks.Planner, sink RecordSubmitter) *PostSubmitter {
	return &PostSubmitter{planner: planner, sink: sink}
}

func (s *PostSubmitter) Submit(ctx context.Context, post CollectedPost, mediaPaths []string) (tasks.Record, bool, error) {
	if s == nil || s.planner == nil || s.sink == nil {
		return tasks.Record{}, false, errors.New("post submitter is not configured")
	}
	if err := ctx.Err(); err != nil {
		return tasks.Record{}, false, err
	}
	post.Source = post.Source.Normalized()
	externalKey := post.ExternalKey()
	if externalKey == "" {
		return tasks.Record{}, false, errors.New("collected post has no stable external key")
	}
	text := strings.TrimSpace(post.Text)
	if translated := strings.TrimSpace(post.TranslatedText); translated != "" && translated != text {
		if text != "" {
			text += "\n\n" + translated
		} else {
			text = translated
		}
	}
	if text == "" && len(mediaPaths) == 0 {
		return tasks.Record{}, false, errors.New("collected post has neither text nor media")
	}
	rawBody := text
	if strings.TrimSpace(post.URL) != "" {
		text = appendSourceURL(text, post.URL)
	}

	payloadClass := tasks.PayloadText
	if len(mediaPaths) > 0 {
		payloadClass = tasks.PayloadMedia
	}
	task := tasks.Task{
		ID:              collectorTaskID(externalKey),
		Kind:            tasks.KindForward,
		Text:            text,
		MediaPaths:      append([]string(nil), mediaPaths...),
		Source:          tasks.RouteSource{Site: post.Source.Platform, Account: post.Source.Account, ContentID: post.Source.ContentID},
		ProducerID:      "collector",
		ExternalKey:     externalKey,
		PayloadClass:    payloadClass,
		SourceOwnership: tasks.SourceOwnedByTGBot,
		Status:          tasks.StatusPending,
	}
	planned, err := s.planner.Plan(task)
	if err != nil {
		return tasks.Record{}, false, fmt.Errorf("plan collected post: %w", err)
	}
	planned = planned.FreezeDeliveries()
	if post.Source.Platform == "instagram" || post.Source.Platform == "x" {
		planned.Text = formatSocialDeliveryText(post, planned, rawBody)
	}
	if post.Source.Platform == "tiktok" {
		for i := range planned.Deliveries {
			delivery := &planned.Deliveries[i]
			if delivery.Platform == tasks.PlatformBilibili && strings.TrimSpace(delivery.SourceURL) == "" {
				delivery.SourceURL = strings.TrimSpace(post.URL)
			}
		}
	}
	if len(planned.Deliveries) == 0 {
		return tasks.Record{}, false, ErrNoRoute
	}
	return s.sink.Submit(ctx, tasks.RecordForTask(planned, "collector", true))
}

func collectorTaskID(externalKey string) string {
	sum := sha256.Sum256([]byte(externalKey))
	return "collector-" + hex.EncodeToString(sum[:12])
}

func appendSourceURL(text, rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" || strings.Contains(text, rawURL) {
		return text
	}
	if text == "" {
		return rawURL
	}
	return text + "\n\n" + rawURL
}

func formatSocialDeliveryText(post CollectedPost, planned tasks.Task, body string) string {
	person := ""
	for _, d := range planned.Deliveries {
		if name := strings.TrimSpace(d.SourceDisplayName); name != "" {
			person = name
			break
		}
	}
	if person == "" {
		person = strings.TrimPrefix(strings.TrimSpace(post.Source.Account), "@")
	}
	platform := socialcaption.PlatformTag(post.Source.Platform)
	subtype := socialcaption.SubtypeTag(platform, post.Kind, post.Kind == "instagram_story")
	when := post.PublishedAt
	if when.IsZero() {
		when = post.DiscoveredAt
	}
	if when.IsZero() {
		when = time.Now()
	}
	return socialcaption.Render(socialcaption.Input{
		Person:       person,
		Platform:     platform,
		Subtype:      subtype,
		URL:          post.URL,
		Body:         body,
		PublishedAt:  when,
		IncludeTgbot: true,
	})
}
