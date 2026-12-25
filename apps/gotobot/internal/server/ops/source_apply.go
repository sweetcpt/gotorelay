package ops

import (
	"gotobot/internal/media"

	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type SourceApplyPlan struct {
	ID              string    `json:"id"`
	SourceID        string    `json:"source_id"`
	Revision        uint64    `json:"revision"`
	Checksum        string    `json:"checksum"`
	Status          string    `json:"status"`
	Manual          bool      `json:"manual"`
	RequiredService string    `json:"required_service"`
	Mode            string    `json:"mode"`
	Preconditions   []string  `json:"preconditions,omitempty"`
	Blockers        []string  `json:"blockers,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

var ErrSourceApplyStale = errors.New("stale source revision")
var ErrSourceApplyUnavailable = errors.New("source is not eligible for manual apply")

type SourceApplyChecker func(Source) []string

type SourceApplyPlanner struct {
	mu    sync.RWMutex
	path  string
	plans map[string]SourceApplyPlan
}

func NewSourceApplyPlanner(path string) (*SourceApplyPlanner, error) {
	p := &SourceApplyPlanner{path: path, plans: make(map[string]SourceApplyPlan)}
	if strings.TrimSpace(path) == "" {
		return p, nil
	}
	b, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if os.IsNotExist(err) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	var plans []SourceApplyPlan
	if len(b) > 0 {
		if err := json.Unmarshal(b, &plans); err != nil {
			return nil, err
		}
	}
	for _, plan := range plans {
		if plan.ID != "" {
			p.plans[plan.ID] = plan
		}
	}
	return p, nil
}

func (p *SourceApplyPlanner) Get(id string) (SourceApplyPlan, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	v, ok := p.plans[id]
	return v, ok
}

func (p *SourceApplyPlanner) List() []SourceApplyPlan {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]SourceApplyPlan, 0, len(p.plans))
	for _, v := range p.plans {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (p *SourceApplyPlanner) Plan(source Source, checker SourceApplyChecker) (SourceApplyPlan, error) {
	if !source.Enabled || source.State == SourceStateDisabled || source.State == SourceStateArchived {
		return SourceApplyPlan{}, ErrSourceApplyUnavailable
	}
	service, mode, pre := sourceApplyPlatform(source.Platform)
	if service == "" {
		return SourceApplyPlan{}, fmt.Errorf("unsupported source platform")
	}
	if checker != nil {
		pre = append(pre, checker(source)...)
	}
	checksum := sourceApplyChecksum(source)
	h := sha256.Sum256([]byte(source.ID + ":" + fmt.Sprint(source.Revision) + ":" + checksum))
	plan := SourceApplyPlan{ID: hex.EncodeToString(h[:16]), SourceID: source.ID, Revision: source.Revision, Checksum: checksum, Status: "planned", Manual: true, RequiredService: service, Mode: mode, Preconditions: pre, CreatedAt: time.Now().UTC()}
	if strings.EqualFold(source.Platform, "showroom") {
		plan.Preconditions = []string{"no active ffmpeg recording", "no upload"}
	}
	for _, b := range pre {
		if strings.HasPrefix(strings.ToLower(b), "blocked:") {
			plan.Status = "blocked"
			plan.Blockers = append(plan.Blockers, strings.TrimSpace(b[len("blocked:"):]))
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if old, ok := p.plans[plan.ID]; ok {
		return old, nil
	}
	p.plans[plan.ID] = plan
	if err := p.persistLocked(); err != nil {
		delete(p.plans, plan.ID)
		return SourceApplyPlan{}, err
	}
	return plan, nil
}

func sourceApplyPlatform(platform string) (string, string, []string) {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "x", "instagram", "youtube":
		return "idol-monitor", "hot_reload", []string{"server login state verified by helper"}
	case "showroom":
		return "showroom-recorder", "restart", []string{"no active ffmpeg recording", "no upload"}
	case "streamlink":
		return "streamlink-recorder", "hot_reload", []string{"warning: target edits stop that target"}
	case "melink", "joylink", "tiktok", "tiktoklive", "youtubelive", "instagramlive":
		return "tgbot", "restart", []string{"drain queue required", "server login state verified by helper"}
	default:
		return "", "", nil
	}
}

func sourceApplyChecksum(s Source) string {
	projection := struct {
		ID, Platform, AccountID, DisplayName, TargetURL, RoomID, StatusURL, StatusPath string
		Enabled                                                                        bool
		StartDate                                                                      string `json:",omitempty"`
	}{s.ID, s.Platform, s.AccountID, s.DisplayName, s.TargetURL, s.RoomID, s.StatusURL, s.StatusPath, s.Enabled, s.StartDate}
	b, _ := json.Marshal(projection)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (p *SourceApplyPlanner) persistLocked() error {
	if strings.TrimSpace(p.path) == "" {
		return nil
	}
	list := make([]SourceApplyPlan, 0, len(p.plans))
	for _, v := range p.plans {
		list = append(list, v)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p.path), 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p.path), ".source-apply-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(b)
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err := os.Rename(name, p.path); err == nil {
		return nil
	}
	backup, err := os.CreateTemp(filepath.Dir(p.path), filepath.Base(p.path)+".backup-")
	if err != nil {
		return err
	}
	backupName := backup.Name()
	_ = backup.Close()
	_ = os.Remove(backupName)
	if err := os.Rename(p.path, backupName); err != nil {
		return err
	}
	if err := os.Rename(name, p.path); err != nil {
		_ = os.Rename(backupName, p.path)
		return err
	}
	_ = os.Remove(backupName)
	return nil
}
