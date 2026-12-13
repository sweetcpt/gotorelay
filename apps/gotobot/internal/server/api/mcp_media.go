package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"gotobot/internal/server/mcpaction"
	"gotobot/internal/server/mcpquery/taskread"
	"gotobot/internal/config/site"
	"gotobot/internal/scheduler/tasks"
	"sort"
	"time"
)

// Startup wiring advertises only execution paths actually available.
func (s *Server) SetMCPMediaPlatforms(v []string) { s.mcpMediaPlatforms = append([]string{}, v...) }
func (s *Server) MCPMediaPlatforms() []string {
	if s == nil {
		return nil
	}
	if s.mcpMediaPlatforms == nil {
		return []string{"tiktok"}
	}
	return append([]string{}, s.mcpMediaPlatforms...)
}
func (s *Server) MCPMediaSupported() bool {
	return s != nil && s.ledger != nil && s.planner != nil && s.submitter != nil
}
func (s *Server) planMCPMedia(r mcpaction.Request, key string) (tasks.Task, mcpaction.Plan, error) {
	p := mcpaction.Plan{Action: r.Action, Object: r.Object, Changes: []mcpaction.Change{}, Targets: []mcpaction.Target{}, Effect: "download through a guarded platform executor; submit durable task and automatically upload to frozen approved Telegram destinations; not download-only"}
	if !s.MCPMediaSupported() {
		return tasks.Task{}, p, mcpaction.ErrUnsupported
	}
	if mcpaction.ValidateRequest(r) != nil || r.Action != "submit_media" || r.Object != "new:media" || r.Related != "" {
		return tasks.Task{}, p, mcpaction.ErrInvalid
	}
	media, e := site.ParseMCPMedia(r.URL)
	if e != nil {
		return tasks.Task{}, p, mcpaction.ErrUnsupported
	}
	supported := false
	for _, platform := range s.MCPMediaPlatforms() {
		if platform == media.Platform {
			supported = true
			break
		}
	}
	if !supported {
		return tasks.Task{}, p, mcpaction.ErrUnsupported
	}
	canonical := media.URL
	p.Changes = append(p.Changes, mcpaction.Change{Field: "platform", Before: "absent", After: media.Platform}, mcpaction.Change{Field: "media_kind", Before: "absent", After: media.Kind})
	task, _, e := s.taskFromV1Request(createTaskRequest{URL: canonical, Source: tasks.RouteSource{Site: media.Platform, Account: media.Account, ContentID: media.ContentID}}, site.MCPMediaProducer, "preview")
	if e != nil {
		return tasks.Task{}, p, mcpaction.ErrInvalid
	}
	task, e = s.planner.Plan(task)
	if e != nil {
		return tasks.Task{}, p, mcpaction.ErrUnavailable
	}
	selected := map[string]bool{}
	for _, v := range r.Targets {
		selected[v] = true
	}
	found := map[string]bool{}
	out := []tasks.Delivery{}
	for _, d := range task.FreezeDeliveries().Deliveries {
		alias := taskread.KeyedAlias([]byte(key), "tgt_", d.TargetID)
		if len(selected) > 0 && !selected[alias] {
			continue
		}
		if d.Platform != tasks.PlatformTelegram || d.Target.Empty() || d.TargetID == "" || len(d.DependsOn) > 0 {
			return tasks.Task{}, p, mcpaction.ErrUnsupported
		}
		if found[alias] {
			return tasks.Task{}, p, mcpaction.ErrConflict
		}
		found[alias] = true
		out = append(out, d)
		p.Targets = append(p.Targets, mcpaction.Target{Alias: alias, Platform: "telegram", Required: d.Required})
	}
	if len(out) == 0 || len(out) > 16 || len(selected) > 0 && len(found) != len(selected) {
		return tasks.Task{}, p, mcpaction.ErrForbidden
	}
	task.Deliveries = out
	task.Target = out[0].Target
	task.MCPScoped = true
	p.Changes = append(p.Changes, mcpaction.Change{Field: "media", Before: "absent", After: canonical})
	sort.Slice(p.Targets, func(i, j int) bool { return p.Targets[i].Alias < p.Targets[j].Alias })
	snapshot := append([]tasks.Delivery(nil), out...)
	for i := range snapshot {
		snapshot[i].UpdatedAt = time.Time{}
	}
	b, _ := json.Marshal([]any{canonical, task.Source, snapshot})
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte("mcp-media-plan-v1\x00"))
	h.Write(b)
	p.Revision = hex.EncodeToString(h.Sum(nil))
	return task, p, nil
}
func (s *Server) PreviewMCPMedia(ctx context.Context, r mcpaction.Request, key string) (mcpaction.Plan, error) {
	if ctx.Err() != nil {
		return mcpaction.Plan{}, ctx.Err()
	}
	_, p, e := s.planMCPMedia(r, key)
	return p, e
}
func (s *Server) ApplyMCPMedia(ctx context.Context, r mcpaction.Request, expected mcpaction.Plan, id, key string) (mcpaction.Outcome, error) {
	task, p, e := s.planMCPMedia(r, key)
	if e != nil {
		return mcpaction.Outcome{}, e
	}
	if p.Revision != expected.Revision {
		return mcpaction.Outcome{}, mcpaction.ErrConflict
	}
	task.ID = "mcp-media-" + id
	task.ExternalKey = id
	record, _, e := s.submitter.Submit(ctx, tasks.RecordForTask(task, "mcp-action", true))
	if e != nil {
		if errors.Is(e, tasks.ErrIdempotencyConflict) {
			return mcpaction.Outcome{}, mcpaction.ErrConflict
		}
		return mcpaction.Outcome{}, mcpaction.ErrUncertain
	}
	return mcpaction.Outcome{State: "queued", TaskID: record.ID, TaskStatus: string(record.Status), QueueState: string(record.Queue.State), BusinessUpdatedAt: record.UpdatedAt, Evidence: "durable_task_accepted"}, nil
}
