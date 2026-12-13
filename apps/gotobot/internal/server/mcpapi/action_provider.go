package mcpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"gotobot/internal/server/mcpaction"
	"gotobot/internal/scheduler/tasks"
)

// Narrow, typed seams bind to the actual existing business implementations.
// No HTTP handler simulation, raw legacy endpoint, or arbitrary action name.
type taskActionBackend interface {
	TaskActionSupported(string) bool
	PreviewTaskAction(context.Context, mcpaction.Request) (mcpaction.Plan, error)
	ApplyTaskAction(context.Context, mcpaction.Request, mcpaction.Plan, string) (mcpaction.Outcome, error)
}
type monitorActionBackend interface {
	MonitorActionSupported(string) bool
	PreviewMonitorAction(context.Context, mcpaction.Request) (mcpaction.Plan, error)
	ApplyMonitorAction(context.Context, mcpaction.Request, mcpaction.Plan, string) (mcpaction.Outcome, error)
}
type configActionBackend interface {
	ConfigActionSupported(string) bool
	PreviewConfigAction(context.Context, mcpaction.Request) (mcpaction.Plan, error)
	ApplyConfigAction(context.Context, mcpaction.Request, mcpaction.Plan, string) (mcpaction.Outcome, error)
}
type mediaActionBackend interface {
	MCPMediaSupported() bool
	PreviewMCPMedia(context.Context, mcpaction.Request, string) (mcpaction.Plan, error)
	ApplyMCPMedia(context.Context, mcpaction.Request, mcpaction.Plan, string, string) (mcpaction.Outcome, error)
}

func (p *LedgerProvider) ValidatePythonForward(ctx context.Context, id string, task tasks.Task) error {
	if p == nil || p.domain == nil || p.actions == nil {
		return mcpaction.ErrUnavailable
	}
	return p.domain.ValidatePythonForward(ctx, id, task)
}

type businessActions struct {
	p        *LedgerProvider
	media    mediaActionBackend
	aliasKey string
}

func (b *businessActions) MediaPlatforms() []string {
	if m, ok := b.media.(interface{ MCPMediaPlatforms() []string }); ok {
		return m.MCPMediaPlatforms()
	}
	return nil
}
func (b *businessActions) Supports(a string) bool {
	if a == "submit_media" {
		return b.media != nil && b.media.MCPMediaSupported()
	}
	if t, ok := any(b.p.domain).(taskActionBackend); ok && t.TaskActionSupported(a) {
		return true
	}
	if m, ok := any(b.p.domain).(monitorActionBackend); ok && m.MonitorActionSupported(a) {
		return true
	}
	if c, ok := any(b.p.domain).(configActionBackend); ok && c.ConfigActionSupported(a) {
		return true
	}
	return false
}
func (b *businessActions) Preview(ctx context.Context, r mcpaction.Request) (mcpaction.Plan, error) {
	if r.Action == "submit_media" && b.media != nil && b.media.MCPMediaSupported() {
		return b.media.PreviewMCPMedia(ctx, r, b.aliasKey)
	}
	if t, ok := any(b.p.domain).(taskActionBackend); ok && t.TaskActionSupported(r.Action) {
		return t.PreviewTaskAction(ctx, r)
	}
	if m, ok := any(b.p.domain).(monitorActionBackend); ok && m.MonitorActionSupported(r.Action) {
		return m.PreviewMonitorAction(ctx, r)
	}
	if c, ok := any(b.p.domain).(configActionBackend); ok && c.ConfigActionSupported(r.Action) {
		return c.PreviewConfigAction(ctx, r)
	}
	return mcpaction.Plan{}, mcpaction.ErrUnsupported
}
func (b *businessActions) Apply(ctx context.Context, r mcpaction.Request, p mcpaction.Plan, id string) (mcpaction.Outcome, error) {
	if r.Action == "submit_media" && b.media != nil && b.media.MCPMediaSupported() {
		return b.media.ApplyMCPMedia(ctx, r, p, id, b.aliasKey)
	}
	if t, ok := any(b.p.domain).(taskActionBackend); ok && t.TaskActionSupported(r.Action) {
		return t.ApplyTaskAction(ctx, r, p, id)
	}
	if m, ok := any(b.p.domain).(monitorActionBackend); ok && m.MonitorActionSupported(r.Action) {
		return m.ApplyMonitorAction(ctx, r, p, id)
	}
	if c, ok := any(b.p.domain).(configActionBackend); ok && c.ConfigActionSupported(r.Action) {
		return c.ApplyConfigAction(ctx, r, p, id)
	}
	return mcpaction.Outcome{}, mcpaction.ErrUnsupported
}
func (b *businessActions) Observe(ctx context.Context, o mcpaction.Outcome) (mcpaction.Outcome, error) {
	d, e := b.p.GetTask(ctx, o.TaskID)
	if e != nil {
		return o, e
	}
	if d == nil {
		o.State = "uncertain"
		o.ErrorCode = "task_evidence_missing"
		o.Evidence = "task_missing_after_acceptance"
		o.Retryable = false
		return o, nil
	}
	o.TaskStatus = d.Status
	o.QueueState = d.QueueState
	o.DoneDeliveries = d.DoneDeliveries
	o.FailedDeliveries = d.FailedDeliveries
	o.UncertainDeliveries = d.UncertainDeliveries
	o.PendingDeliveries = d.PendingDeliveries
	o.RequiredDeliveriesComplete = &d.RequiredDeliveriesComplete
	o.BusinessUpdatedAt = d.UpdatedAt
	o.BusinessFinishedAt = d.QueueFinishedAt
	o.Retryable = d.Retryable
	o.Evidence = "task_ledger_observation"
	switch {
	case !d.Terminal && (d.QueueState == "running" || d.Status == "downloading" || d.Status == "uploading" || (d.PendingDeliveries > 0 && d.Status != "failed")):
		o.State = "running"
	case d.UncertainDeliveries > 0 || d.Deliveries.Unknown > 0:
		o.State = "uncertain"
		o.ErrorCode = "delivery_evidence_uncertain"
		o.Retryable = false
	case d.Status == "canceled":
		o.State = "blocked"
		o.ErrorCode = "task_canceled"
	case d.Status == "failed" || d.Terminal && d.FailedDeliveries > 0:
		o.State = "failed"
		o.ErrorCode = "task_or_delivery_failed"
	case (d.Status == "done" || d.Status == "cleanup_pending" || d.Status == "cleaned") && d.RequiredDeliveriesComplete && d.PendingDeliveries == 0 && d.Deliveries.Total > 0 && d.DoneDeliveries > 0:
		o.State = "succeeded"
		o.Evidence = "required_delivery_evidence_complete"
	case d.Terminal:
		o.State = "uncertain"
		o.ErrorCode = "delivery_evidence_missing"
		o.Retryable = false
	case d.Status == "downloading" || d.Status == "uploading" || d.QueueState == "running":
		o.State = "running"
	default:
		o.State = "queued"
	}
	return o, nil
}

// OpenActions is the shared production and isolated-fixture construction path.
// Derive a separate persistent signing key and credential identity; never
// give signing/approval secrets to the adapter or model.
func (p *LedgerProvider) OpenActions(media any, c mcpaction.Config, privateKey, writeToken string) (*mcpaction.Service, error) {
	if p == nil || p.domain == nil || p.actions != nil || len(privateKey) < 32 || len(writeToken) < 32 || hmac.Equal([]byte(privateKey), []byte(writeToken)) {
		return nil, mcpaction.ErrInvalid
	}
	derive := func(label string, v any) []byte {
		data, _ := json.Marshal(v)
		h := hmac.New(sha256.New, []byte(privateKey))
		h.Write([]byte(label))
		h.Write([]byte{0})
		h.Write(data)
		return h.Sum(nil)
	}
	identity, _ := json.Marshal([]string{"gotorelay-read-v1", c.Owner, c.Node})
	h := hmac.New(sha256.New, []byte(privateKey))
	h.Write(identity)
	b := &businessActions{p: p, aliasKey: string(h.Sum(nil))}
	if m, ok := media.(mediaActionBackend); ok {
		b.media = m
	}
	c.Key = derive("mcp-action-store", []string{c.Owner, c.Node, c.Identity})
	c.CredentialID = hex.EncodeToString(derive("mcp-action-credential", writeToken))
	c.Backend = b
	s, e := mcpaction.Open(c)
	if e != nil {
		return nil, e
	}
	p.actions = s
	return s, nil
}
func (p *LedgerProvider) ActionService() *mcpaction.Service {
	if p == nil {
		return nil
	}
	return p.actions
}
