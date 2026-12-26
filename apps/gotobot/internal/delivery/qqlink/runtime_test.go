package qqlink

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gotobot/internal/collector"
)

func TestPerRoomStartNeverReplaysOldPosts(t *testing.T) {
	cutoff := time.Now().UTC().Truncate(time.Second)
	var cfg Config
	if err := json.Unmarshal([]byte(`{"enabled":true,"target_group_openid":"group","source_rooms":{"joylink":["46"]},"not_before":"2020-01-01T00:00:00Z","source_not_before":{"joylink:46":"`+cutoff.Format(time.RFC3339)+`"}}`), &cfg); err != nil {
		t.Fatal(err)
	}
	c := &cacheStub{entries: []collectors.ReplayCachedPost{post(cutoff.Add(-time.Second), "100"), post(cutoff.Add(time.Second), "101")}}
	s := &senderStub{}
	r, err := New(cfg, filepath.Join(t.TempDir(), "ledger.json"), c, s)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 1 {
		t.Fatalf("sent %d posts, want only post after room cutoff", len(s.calls))
	}
}

func TestRemovedAndReaddedRoomsDoNotSendOldQueuedEntries(t *testing.T) {
	now := time.Now().UTC()
	sender := &senderStub{}
	cache := &cacheStub{}
	r := runtimeFor(t, cache, sender)
	r.state.Started = now.Add(-24 * time.Hour)
	r.state.Entries["melink:43:1"] = &Entry{Key: "melink:43:1", At: now.Add(-time.Hour), Operations: []Operation{{Text: "old", Status: "pending"}}}
	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(sender.calls) != 0 {
		t.Fatal("removed room was sent")
	}
	r.cfg.Rooms["melink"] = []string{"43"}
	r.cfg.SourceNotBefore = map[string]time.Time{"melink:43": now}
	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(sender.calls) != 0 {
		t.Fatal("readded room sent old queued entry")
	}
}

func TestRemovedRoomUncertainDeliveryBlocksAllSending(t *testing.T) {
	for _, status := range []string{"sending", "uncertain"} {
		t.Run(status, func(t *testing.T) {
			now := time.Now().UTC()
			sender := &senderStub{}
			r := runtimeFor(t, &cacheStub{}, sender)
			r.state.Started = now.Add(-24 * time.Hour)
			r.state.Entries["melink:43:1"] = &Entry{Key: "melink:43:1", At: now.Add(-time.Hour), Operations: []Operation{{Text: "unknown", Status: status}}}
			r.state.Entries["joylink:46:2"] = &Entry{Key: "joylink:46:2", At: now.Add(-2 * time.Hour), Operations: []Operation{{Text: "pending", Status: "pending"}}}
			if err := r.Tick(context.Background()); err == nil {
				t.Fatal("unknown delivery must block group globally")
			}
			if len(sender.calls) != 0 {
				t.Fatal("sent while another room delivery is uncertain")
			}
		})
	}
}

func TestSourceCutoffCanReplaceBaselineForNewRoom(t *testing.T) {
	cfg := Config{Enabled: true, AppID: "app", Secret: "secret", Groups: []TargetConfig{{ID: "123456", GroupNumber: "123456", Group: "bound", Enabled: true, Rooms: map[string][]string{"joylink": {"46"}, "melink": {"43"}}, Baselines: map[string]string{"joylink:46": "100"}, SourceNotBefore: map[string]time.Time{"melink:43": time.Now().UTC()}}}}
	if err := ValidateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	delete(cfg.Groups[0].SourceNotBefore, "melink:43")
	if err := ValidateConfig(cfg); err == nil {
		t.Fatal("unbounded source accepted")
	}
}

func TestFleetUsesConfiguredRoomCutoff(t *testing.T) {
	cutoff := time.Now().UTC().Truncate(time.Second)
	cfg := Config{Enabled: true, AppID: "app", Secret: "secret", Groups: []TargetConfig{{ID: "123456", GroupNumber: "123456", Group: "bound", Enabled: true, Rooms: map[string][]string{"joylink": {"46"}}, SourceNotBefore: map[string]time.Time{"joylink:46": cutoff}}}}
	cache := &cacheStub{entries: []collectors.ReplayCachedPost{post(cutoff.Add(-time.Second), "100"), post(cutoff.Add(time.Second), "101")}}
	sender := &senderStub{}
	fleet, err := newFleet(cfg, t.TempDir(), "", cache, func(Config) Sender { return sender }, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(fleet.targets) != 1 {
		t.Fatalf("targets=%d", len(fleet.targets))
	}
	if err := fleet.targets[0].runtime.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(sender.calls) != 1 {
		t.Fatalf("fleet sent %d posts, want one", len(sender.calls))
	}
}

type cacheStub struct{ entries []collectors.ReplayCachedPost }

func (c *cacheStub) List(string, string) ([]collectors.ReplayCachedPost, error) {
	return c.entries, nil
}

type senderStub struct {
	calls []Operation
	err   error
}

func (s *senderStub) Send(_ context.Context, o Operation) (string, error) {
	s.calls = append(s.calls, o)
	if s.err != nil {
		return "", s.err
	}
	return "receipt", nil
}

type gatedSender struct {
	senderStub
	allowed  bool
	checks   int
	checkErr error
}

func (s *gatedSender) GroupProactiveAllowed(context.Context) (bool, error) {
	s.checks++
	return s.allowed, s.checkErr
}

func post(at time.Time, id string) collectors.ReplayCachedPost {
	return collectors.ReplayCachedPost{Post: collectors.CollectedPost{Source: collectors.SourceIdentity{Platform: "joylink", Account: "46", ContentID: id}, Author: "示例成员13", Text: "本文", PublishedAt: at}}
}
func runtimeFor(t *testing.T, c *cacheStub, s Sender) *Runtime {
	t.Helper()
	r, err := New(Config{Enabled: true, Group: "opaque-group", Rooms: map[string][]string{"joylink": {"46"}}}, filepath.Join(t.TempDir(), "ledger.json"), c, s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func TestLatestBaselineResumeAndEveryAttachmentCaption(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	c := &cacheStub{[]collectors.ReplayCachedPost{post(now.Add(-time.Hour), "old")}}
	s := &senderStub{}
	r := runtimeFor(t, c, s)
	r.now = func() time.Time { return now }
	if err := r.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 0 {
		t.Fatal("historical message sent")
	}
	p := post(now.Add(time.Second), "new")
	p.Post.Media = []collectors.MediaCandidate{{Type: "image"}, {Type: "video"}}
	p.MediaPaths = []string{"image.jpg", "video.mp4"}
	c.entries = append(c.entries, p)
	if err := r.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 3 {
		t.Fatalf("got %d sends, want body plus one send per attachment", len(s.calls))
	}
	if s.calls[0].Path != "" || s.calls[1].Path != "image.jpg" || s.calls[2].Path != "video.mp4" {
		t.Fatalf("unexpected send order or duplicate attachment labels: %#v", s.calls)
	}
	for _, o := range s.calls {
		if !strings.Contains(o.Text, "示例成员13") || !strings.Contains(o.Text, "JST") {
			t.Fatal("unlabelled message")
		}
	}
	if !strings.Contains(s.calls[1].Text, "附件 1/2") || !strings.Contains(s.calls[2].Text, "附件 2/2") {
		t.Fatal("attachment labels must be carried by their media messages")
	}
	r2, err := New(r.cfg, r.path, c, s)
	if err != nil {
		t.Fatal(err)
	}
	if err = r2.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 3 {
		t.Fatal("restart duplicated a receipt")
	}
}
func TestUnknownSendBlocksRestartAndLaterPosts(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	c := &cacheStub{}
	s := &senderStub{err: errors.New("transport timeout")}
	r := runtimeFor(t, c, s)
	r.now = func() time.Time { return now }
	if err := r.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	c.entries = []collectors.ReplayCachedPost{post(now.Add(time.Second), "first"), post(now.Add(2*time.Second), "later")}
	if r.Tick(ctx) == nil {
		t.Fatal("unknown result accepted")
	}
	r2, err := New(r.cfg, r.path, c, s)
	if err != nil {
		t.Fatal(err)
	}
	s.err = nil
	if r2.Tick(ctx) == nil {
		t.Fatal("unknown result automatically retried")
	}
	if len(s.calls) != 1 {
		t.Fatal("duplicate or out-of-order send")
	}
}
func TestPersistenceFailureMakesNoExternalCall(t *testing.T) {
	now := time.Now().UTC()
	c := &cacheStub{}
	s := &senderStub{}
	r := runtimeFor(t, c, s)
	r.now = func() time.Time { return now }
	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.entries = []collectors.ReplayCachedPost{post(now.Add(time.Second), "new")}
	if err := os.Remove(r.path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(r.path, 0700); err != nil {
		t.Fatal(err)
	}
	if r.Tick(context.Background()) == nil {
		t.Fatal("save unexpectedly succeeded")
	}
	if len(s.calls) != 0 {
		t.Fatal("send occurred without durable intent")
	}
}

func TestGroupPermissionFalseKeepsQueueAndTrueResumes(t *testing.T) {
	now := time.Now().UTC()
	c := &cacheStub{[]collectors.ReplayCachedPost{post(now.Add(time.Second), "new")}}
	s := &gatedSender{}
	r := runtimeFor(t, c, s)
	r.now = func() time.Time { return now }

	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 0 {
		t.Fatal("sent while group proactive permission was disabled")
	}
	if got := r.state.Entries["joylink:46:new"].Operations[0].Status; got != "pending" {
		t.Fatalf("queued operation status = %q, want pending", got)
	}

	s.allowed = true
	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 1 || s.checks != 2 {
		t.Fatalf("sends=%d permission checks=%d, want 1 send and 2 checks", len(s.calls), s.checks)
	}
}

func TestGroupPermissionCheckErrorMakesNoExternalCall(t *testing.T) {
	now := time.Now().UTC()
	c := &cacheStub{[]collectors.ReplayCachedPost{post(now.Add(time.Second), "new")}}
	s := &gatedSender{allowed: true, checkErr: errors.New("state lookup failed")}
	r := runtimeFor(t, c, s)
	r.now = func() time.Time { return now }

	if err := r.Tick(context.Background()); err == nil {
		t.Fatal("permission lookup error was ignored")
	}
	if len(s.calls) != 0 {
		t.Fatal("sent without a confirmed group permission state")
	}
}

func TestSourceHeadBaselineAllowsDelayedNewPosts(t *testing.T) {
	now := time.Now().UTC()
	c := &cacheStub{}
	s := &senderStub{}
	r := runtimeFor(t, c, s)
	r.cfg.Baselines = map[string]string{"joylink:46": "100"}
	r.now = func() time.Time { return now }
	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A newly collected source ID can have been published before startup.
	c.entries = []collectors.ReplayCachedPost{post(time.Time{}, "100"), post(now.Add(-time.Minute), "101")}
	if err := r.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 1 {
		t.Fatalf("delayed new source ID lost or history sent: %d", len(s.calls))
	}
}

func TestCleanedHistoricalMediaDoesNotStallQQDelivery(t *testing.T) {
	now := time.Now().UTC()
	cleaned := post(now.Add(time.Second), "101")
	cleaned.Post.Media = []collectors.MediaCandidate{{ID: "m1", Type: "image"}}
	cleaned.MediaMissing = true
	intact := post(now.Add(2*time.Second), "102")

	c := &cacheStub{entries: []collectors.ReplayCachedPost{cleaned, intact}}
	s := &senderStub{}
	r := runtimeFor(t, c, s)
	r.now = func() time.Time { return now }
	if err := r.Tick(context.Background()); err != nil {
		t.Fatalf("Tick failed with cleaned media entry: %v", err)
	}
	if len(s.calls) != 1 {
		t.Fatalf("sent %d operations, want 1 intact post", len(s.calls))
	}
	if _, queued := r.state.Entries[cleaned.Post.ExternalKey()]; queued {
		t.Fatal("cleaned media post must not be marked queued or delivered")
	}
}
