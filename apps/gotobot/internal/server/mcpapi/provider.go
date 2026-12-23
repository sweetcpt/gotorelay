package mcpapi

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"gotobot/internal/server/mcpaction"
	"gotobot/internal/server/mcpquery/taskread"
	"gotobot/internal/server/ops"
	"time"
)

var errInvalidQuery = errors.New("invalid query")
var errMissingTask = errors.New("missing task")

// LedgerProvider is shared by normal startup and isolated integration tests.
type LedgerProvider struct {
	tasks   *taskread.Reader
	domain  *ops.MCPReadService
	actions *mcpaction.Service
}

// NewLedgerProvider is a task-only constructor with a per-instance private key.
// Production uses NewBusinessProvider with a separately configured stable key.
func NewLedgerProvider(source taskread.RecordSource, token, owner, node string) (*LedgerProvider, error) {
	if token == "" {
		return nil, errors.New("missing credential")
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return newLedgerProvider(source, key, owner, node)
}
func newLedgerProvider(source taskread.RecordSource, key []byte, owner, node string) (*LedgerProvider, error) {
	if source == nil || len(key) < 32 {
		return nil, errors.New("missing task source or private signing key")
	}
	identity, _ := json.Marshal([]string{"gotorelay-read-v1", owner, node})
	mac := hmac.New(sha256.New, key)
	mac.Write(identity)
	secret := mac.Sum(nil)
	r := taskread.NewReader(source)
	if err := r.Configure(taskread.SecurityConfig{Secret: secret, ServiceID: owner, NodeID: node}); err != nil {
		return nil, err
	}
	return &LedgerProvider{tasks: r}, nil
}

// NewBusinessProvider is the single production/isolated-fixture assembly path.
func NewBusinessProvider(source taskread.RecordSource, dashboard *ops.Dashboard, token, signingKey, owner, node string) (*LedgerProvider, error) {
	if len(token) < 32 || len(signingKey) < 32 || hmac.Equal([]byte(token), []byte(signingKey)) {
		return nil, errors.New("MCP requires distinct authentication and private signing keys")
	}
	p, err := newLedgerProvider(source, []byte(signingKey), owner, node)
	if err != nil {
		return nil, err
	}
	identity, _ := json.Marshal([]string{"gotorelay-read-v1", owner, node})
	mac := hmac.New(sha256.New, []byte(signingKey))
	mac.Write(identity)
	p.domain, err = ops.NewMCPReadService(dashboard, string(mac.Sum(nil)))
	if err != nil {
		return nil, err
	}
	p.tasks.ConfigureStorage(p.domain.InspectTask, p.domain.InspectArtifact)
	return p, nil
}

// SetOwnerDirectMode enables relaxed readability for non-credential task fields
// while keeping credential/token/cookie redaction active.
func (p *LedgerProvider) SetOwnerDirectMode(enabled bool) {
	if p != nil && p.tasks != nil {
		p.tasks.SetOwnerDirectMode(enabled)
	}
}
func readerFilter(f TaskFilter, p Page) taskread.Filter {
	return taskread.Filter{Kind: f.Kind, Status: f.Status, Site: f.Site, TargetAlias: f.TargetAlias, SourceAlias: f.SourceAlias, Search: f.Search, TimeRange: f.TimeRange, FailureKind: f.FailureKind, Origin: f.Origin, RetryableOnly: f.RetryableOnly, UncertainOnly: f.UncertainOnly, FailedOnly: f.FailedOnly, ActiveOnly: f.ActiveOnly, FailedFirst: f.FailedFirst, Limit: p.Limit, Cursor: p.Cursor}
}
func (p *LedgerProvider) HealthSnapshot(ctx context.Context) (HealthData, error) {
	return HealthData{OK: true}, ctx.Err()
}
func (p *LedgerProvider) ListTasks(ctx context.Context, f TaskFilter, page Page) (TaskPage, error) {
	return p.tasks.List(ctx, readerFilter(f, page))
}
func (p *LedgerProvider) GetTask(ctx context.Context, id string) (*TaskDetail, error) {
	d, ok, e := p.tasks.Get(ctx, id)
	if !ok {
		return nil, e
	}
	return &d, e
}
func (p *LedgerProvider) ListReceipts(ctx context.Context, id string, page Page) (ReceiptPage, error) {
	if d, e := p.GetTask(ctx, id); e != nil {
		return ReceiptPage{}, e
	} else if d == nil {
		return ReceiptPage{}, errMissingTask
	}
	return p.tasks.ListReceipts(ctx, id, page.Limit, page.Cursor)
}
func (p *LedgerProvider) ListMedia(ctx context.Context, id string, page Page) (MediaPage, error) {
	if d, e := p.GetTask(ctx, id); e != nil {
		return MediaPage{}, e
	} else if d == nil {
		return MediaPage{}, errMissingTask
	}
	return p.tasks.ListMedia(ctx, id, page.Limit, page.Cursor)
}
func (p *LedgerProvider) Overview(ctx context.Context) (OverviewData, error) {
	return p.tasks.Overview(ctx, time.Local)
}
