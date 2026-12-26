// Package qqlink delivers cached LINK posts to one explicitly bound QQ group.
// It does not collect sources, download media, or modify Telegram delivery state.
package qqlink

import (
	"gotobot/internal/media"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gotobot/internal/collector"
)

// ConfigWriteMu serializes in-process QQ config read-modify-write operations.
var ConfigWriteMu sync.Mutex

type Config struct {
	Enabled           bool                 `json:"enabled"`
	AppID             string               `json:"app_id"`
	Secret            string               `json:"client_secret"`
	TargetGroupNumber string               `json:"target_group_number"`
	Group             string               `json:"target_group_openid"`
	Rooms             map[string][]string  `json:"source_rooms"`
	Baselines         map[string]string    `json:"baseline_ids"`
	Groups            []TargetConfig       `json:"groups,omitempty"`
	NotBefore         time.Time            `json:"not_before,omitempty"`
	SourceNotBefore   map[string]time.Time `json:"source_not_before,omitempty"`
}

type TargetConfig struct {
	ID                  string               `json:"id"`
	GroupNumber         string               `json:"group_number"`
	Group               string               `json:"group_openid"`
	Enabled             bool                 `json:"enabled"`
	BoundAt             time.Time            `json:"bound_at,omitempty"`
	BindingMethod       string               `json:"binding_method,omitempty"`
	HistoryBackfilledAt *time.Time           `json:"history_backfilled_at,omitempty"`
	Rooms               map[string][]string  `json:"source_rooms"`
	Baselines           map[string]string    `json:"baseline_ids,omitempty"`
	NotBefore           time.Time            `json:"not_before,omitempty"`
	SourceNotBefore     map[string]time.Time `json:"source_not_before,omitempty"`
}
type History interface {
	List(string, string) ([]collectors.ReplayCachedPost, error)
}
type Sender interface {
	Send(context.Context, Operation) (string, error)
}
type GroupPermissionChecker interface {
	GroupProactiveAllowed(context.Context) (bool, error)
}
type Operation struct {
	Text    string `json:"text"`
	Path    string `json:"path,omitempty"`
	Type    string `json:"type,omitempty"`
	Status  string `json:"status"`
	Receipt string `json:"receipt,omitempty"`
}
type Entry struct {
	Key        string      `json:"key"`
	At         time.Time   `json:"published_at"`
	Operations []Operation `json:"operations"`
}
type ledger struct {
	Version   int               `json:"version"`
	Group     string            `json:"group_openid"`
	Started   time.Time         `json:"started_at"`
	NotBefore time.Time         `json:"not_before,omitempty"`
	Baselines map[string]string `json:"baseline_ids"`
	Entries   map[string]*Entry `json:"entries"`
}
type Runtime struct {
	cfg               Config
	path              string
	history           History
	sender            Sender
	state             ledger
	now               func() time.Time
	permissionKnown   bool
	permissionAllowed bool
	mediaMissing      int
}

func New(cfg Config, path string, history History, sender Sender) (*Runtime, error) {
	if cfg.Group == "" || len(cfg.Rooms) == 0 || history == nil || sender == nil {
		return nil, errors.New("QQ binding or sources missing")
	}
	for platform, rooms := range cfg.Rooms {
		if (platform != "joylink" && platform != "melink") || len(rooms) == 0 {
			return nil, errors.New("unsupported QQ source scope")
		}
	}
	r := &Runtime{cfg: cfg, path: path, history: history, sender: sender, now: time.Now, state: ledger{Version: 1, Group: cfg.Group, NotBefore: cfg.NotBefore, Entries: map[string]*Entry{}}}
	b, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err == nil {
		if json.Unmarshal(b, &r.state) != nil || r.state.Version != 1 || r.state.Group != cfg.Group || r.state.Started.IsZero() || r.state.Entries == nil || !r.state.NotBefore.Equal(cfg.NotBefore) {
			return nil, errors.New("QQ ledger invalid or belongs to another group")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return r, nil
}

// DurableWrite syncs both file and directory before acknowledging progress.
func DurableWrite(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".qq-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
func (r *Runtime) save() error {
	b, err := json.MarshalIndent(r.state, "", "  ")
	if err != nil {
		return err
	}
	return DurableWrite(r.path, b)
}
func (r *Runtime) Initialize() error {
	if !r.state.Started.IsZero() {
		return nil
	}
	r.state.Started = r.now().UTC()
	r.state.Baselines = r.cfg.Baselines
	r.state.NotBefore = r.cfg.NotBefore
	if err := r.save(); err != nil {
		r.state.Started = time.Time{}
		return err
	}
	return nil
}
func header(p collectors.CollectedPost) string {
	name := strings.TrimSpace(p.Metadata["room_name"])
	if name == "" {
		name = strings.TrimSpace(p.Author)
	}
	return "#" + strings.TrimLeft(name, "#") + "\n" + p.PublishedAt.In(time.FixedZone("JST", 9*3600)).Format("2006-01-02 15:04:05 JST")
}
func plan(p collectors.ReplayCachedPost) ([]Operation, error) {
	if p.Post.PublishedAt.IsZero() || (strings.TrimSpace(p.Post.Author) == "" && strings.TrimSpace(p.Post.Metadata["room_name"]) == "") {
		return nil, errors.New("QQ source author or original timestamp missing")
	}
	if len(p.MediaPaths) != len(p.Post.Media) {
		return nil, errors.New("QQ attachment paths incomplete")
	}
	h := header(p.Post)
	text := []rune(strings.TrimSpace(p.Post.Text))
	var out []Operation
	for len(text) > 0 {
		n := min(1000, len(text))
		out = append(out, Operation{Text: h + "\n" + string(text[:n]), Status: "pending"})
		text = text[n:]
	}
	for i, path := range p.MediaPaths {
		label := fmt.Sprintf("%s\n附件 %d/%d", h, i+1, len(p.MediaPaths))
		out = append(out, Operation{Text: label, Path: path, Type: p.Post.Media[i].Type, Status: "pending"})
	}
	if len(out) == 0 {
		out = append(out, Operation{Text: h + "\n（无正文）", Status: "pending"})
	}
	return out, nil
}

// Tick is serialized by Run. Every unfinished entry is processed in source-time
// order; an unknown send result blocks later posts and cannot be retried blindly.
func (r *Runtime) Tick(ctx context.Context) error {
	if err := r.Initialize(); err != nil {
		return err
	}
	// A previously attempted send may have succeeded even if its source has
	// since been deselected. Preserve the group-wide stop until reconciled;
	// filtering that entry first would allow unrelated pending posts through.
	for _, entry := range r.state.Entries {
		if entry == nil {
			return errors.New("QQ ledger entry invalid")
		}
		for _, operation := range entry.Operations {
			if operation.Status != "pending" && operation.Status != "done" {
				return errors.New("QQ result uncertain; automatic delivery blocked")
			}
		}
	}
	missing := 0
	for platform, rooms := range r.cfg.Rooms {
		for _, room := range rooms {
			posts, err := r.history.List(platform, room)
			if err != nil {
				return errors.New("QQ cache read failed")
			}
			for _, p := range posts {
				if cutoff := r.cfg.SourceNotBefore[platform+":"+room]; !cutoff.IsZero() && !p.Post.PublishedAt.After(cutoff) {
					continue
				}
				if !r.state.NotBefore.IsZero() {
					if p.Post.PublishedAt.Before(r.state.NotBefore) {
						continue
					}
				} else if baseline := r.state.Baselines[platform+":"+room]; baseline != "" {
					limit, err := strconv.ParseUint(baseline, 10, 64)
					if err != nil {
						return errors.New("QQ baseline ID invalid")
					}
					id, err := strconv.ParseUint(p.Post.Source.ContentID, 10, 64)
					if err != nil {
						return errors.New("QQ source ID invalid")
					}
					if id <= limit {
						continue
					}
				} else if !p.Post.PublishedAt.After(r.state.Started) {
					continue
				}
				if p.Post.PublishedAt.IsZero() {
					return errors.New("QQ cached post missing source timestamp")
				}
				key := p.Post.ExternalKey()
				if key == "" || p.Post.Source.Platform != platform || p.Post.Source.Account != room {
					return errors.New("QQ cache identity mismatch")
				}
				if _, ok := r.state.Entries[key]; ok {
					continue
				}
				// Retention already removed this post's originals. It cannot be
				// sent faithfully, so leave it unqueued (never marked delivered)
				// instead of stalling every room in the group.
				if p.MediaMissing {
					missing++
					continue
				}
				ops, err := plan(p)
				if err != nil {
					return err
				}
				r.state.Entries[key] = &Entry{Key: key, At: p.Post.PublishedAt, Operations: ops}
			}
		}
	}
	if missing != r.mediaMissing {
		if missing > 0 {
			log.Printf("QQ LINK: %d new cached posts skipped; original media already cleaned", missing)
		}
		r.mediaMissing = missing
	}
	if err := r.save(); err != nil {
		return err
	}
	if checker, ok := r.sender.(GroupPermissionChecker); ok {
		allowed, err := checker.GroupProactiveAllowed(ctx)
		if err != nil {
			return err
		}
		if !r.permissionKnown || allowed != r.permissionAllowed {
			if allowed {
				log.Printf("QQ LINK: target group proactive permission enabled; queued delivery resumed")
			} else {
				log.Printf("QQ LINK: target group proactive permission disabled; queued messages retained")
			}
			r.permissionKnown = true
			r.permissionAllowed = allowed
		}
		if !allowed {
			return nil
		}
	}
	entries := make([]*Entry, 0, len(r.state.Entries))
	for _, e := range r.state.Entries {
		parts := strings.SplitN(e.Key, ":", 3)
		if len(parts) != 3 {
			continue
		}
		selected := false
		for _, room := range r.cfg.Rooms[parts[0]] {
			if room == parts[1] {
				selected = true
				break
			}
		}
		if !selected {
			continue
		}
		if cutoff := r.cfg.SourceNotBefore[parts[0]+":"+parts[1]]; !cutoff.IsZero() && !e.At.After(cutoff) {
			continue
		}
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].At.Equal(entries[j].At) {
			return entries[i].Key < entries[j].Key
		}
		return entries[i].At.Before(entries[j].At)
	})
	for _, e := range entries {
		for i := range e.Operations {
			o := &e.Operations[i]
			if o.Status == "done" {
				continue
			}
			if o.Status != "pending" {
				return errors.New("QQ result uncertain; automatic delivery blocked")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			o.Status = "sending"
			if err := r.save(); err != nil {
				o.Status = "pending"
				return err
			}
			receipt, err := r.sender.Send(ctx, *o)
			if err != nil {
				o.Status = "uncertain"
				var rejected *RejectedError
				if errors.As(err, &rejected) {
					o.Status = "pending"
				}
				if saveErr := r.save(); saveErr != nil {
					o.Status = "uncertain"
					return errors.New("QQ send status persistence failed")
				}
				return err
			}
			if receipt == "" {
				o.Status = "uncertain"
				_ = r.save()
				return errors.New("QQ message receipt missing")
			}
			o.Receipt = receipt
			o.Status = "done"
			if err := r.save(); err != nil {
				o.Status = "uncertain"
				return errors.New("QQ receipt persistence failed")
			}
		}
	}
	return nil
}
func (r *Runtime) Run(ctx context.Context) {
	var online atomic.Bool
	if _, ok := r.sender.(*Client); ok {
		// Keep authentication state separate from the single outgoing sender.
		gateway := &Gateway{client: NewClient(r.cfg), path: filepath.Join(filepath.Dir(r.path), "gateway-status.json"), ready: &online}
		go gateway.Run(ctx)
	} else {
		online.Store(true)
	}
	for ctx.Err() == nil {
		delay := 30 * time.Second
		if !online.Load() {
			t := time.NewTimer(2 * time.Second)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			continue
		}
		if err := r.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("QQ LINK: %v", err)
			delay = 5 * time.Minute
			var rejected *RejectedError
			if errors.As(err, &rejected) && rejected.RetryAfter > delay {
				delay = rejected.RetryAfter
			}
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}
