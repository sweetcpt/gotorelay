package mcpaction

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type actionFixture struct {
	revision atomic.Int64
	target   atomic.Int64
	calls    atomic.Int64
	started  chan struct{}
	release  chan struct{}
	state    string
}

func (b *actionFixture) Supports(a string) bool { return a == "rename_person" || a == "submit_media" }
func (b *actionFixture) Preview(_ context.Context, r Request) (Plan, error) {
	revision := "one"
	if b.revision.Load() != 0 {
		revision = "two"
	}
	targets := []Target{}
	if r.Action == "submit_media" {
		alias := "tgt_first"
		if b.target.Load() != 0 {
			alias = "tgt_second"
		}
		targets = append(targets, Target{Alias: alias, Platform: "telegram", Required: true})
	}
	return Plan{Action: r.Action, Object: r.Object, Revision: revision, Changes: []Change{{Field: "name", Before: "old", After: r.Name}}, Targets: targets, Effect: "fixture local change"}, nil
}
func (b *actionFixture) Apply(_ context.Context, _ Request, _ Plan, _ string) (Outcome, error) {
	b.calls.Add(1)
	if b.started != nil {
		close(b.started)
		<-b.release
	}
	st := b.state
	if st == "" {
		st = "succeeded"
	}
	return Outcome{State: st, TaskID: "fixture-task", Evidence: "verified_fixture"}, nil
}
func (b *actionFixture) Observe(_ context.Context, o Outcome) (Outcome, error) {
	o.State = "succeeded"
	return o, nil
}
func actionConfig(t *testing.T, b *actionFixture) Config {
	return Config{Path: filepath.Join(t.TempDir(), "operations.json"), Owner: "owner", Node: "node", Identity: "operator", CredentialID: strings.Repeat("a", 64), Key: []byte(strings.Repeat("k", 32)), Scopes: []string{ScopeMonitor, ScopeTask, ScopeOperations}, Grants: []Grant{{Action: "rename_person", Objects: []string{"per_fixture"}}, {Action: "submit_media", Objects: []string{"new:media"}}}, Backend: b}
}
func renameRequest() Request {
	return Request{Action: "rename_person", Object: "per_fixture", Name: "New Name"}
}
func mustOpen(t *testing.T, c Config) *Service {
	t.Helper()
	s, e := Open(c)
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func prepareOK(t *testing.T, s *Service, k string) Operation {
	t.Helper()
	o, e := s.Prepare(context.Background(), renameRequest(), k)
	if e != nil {
		t.Fatal(e)
	}
	return o
}
func approveOK(t *testing.T, s *Service, o Operation) {
	t.Helper()
	if _, e := s.Approve(context.Background(), o.ID, o.PlanDigest); e != nil {
		t.Fatal(e)
	}
}
func waitOperation(t *testing.T, s *Service, id string) Operation {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		o, e := s.Get(context.Background(), id)
		if e != nil {
			t.Fatal(e)
		}
		if o.State != "running" && o.State != "queued" {
			return o
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("operation did not finish")
	return Operation{}
}
func TestPersistedApprovalAndIdempotency(t *testing.T) {
	ctx := context.Background()
	b := &actionFixture{}
	c := actionConfig(t, b)
	s := mustOpen(t, c)
	o := prepareOK(t, s, "stable-key-1")
	if o.State != "awaiting_approval" || !o.Plan.RequiresApproval {
		t.Fatal(o)
	}
	if _, e := s.Execute(ctx, o.ID, o.PlanDigest); !errors.Is(e, ErrForbidden) {
		t.Fatal(e)
	}
	if _, e := s.Approve(ctx, o.ID, strings.Repeat("0", 64)); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	if _, e := s.Prepare(ctx, Request{Action: "rename_person", Object: "per_fixture", Name: "Different Name"}, "stable-key-1"); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	if _, e := s.Prepare(ctx, Request{Action: "rename_person", Object: "per_other", Name: "New"}, "outside-key"); !errors.Is(e, ErrForbidden) {
		t.Fatal(e)
	}
	approveOK(t, s, o)
	if e := s.Close(); e != nil {
		t.Fatal(e)
	}
	s = mustOpen(t, c)
	defer s.Close()
	if p := prepareOK(t, s, "stable-key-1"); p.ID != o.ID || p.State != "approved" {
		t.Fatal(p)
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := s.Execute(ctx, o.ID, o.PlanDigest); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if v := waitOperation(t, s, o.ID); v.State != "succeeded" || b.calls.Load() != 1 {
		t.Fatal(v, b.calls.Load())
	}
	if e := s.Close(); e != nil {
		t.Fatal(e)
	}
	s2 := mustOpen(t, c)
	defer s2.Close()
	if _, e := s2.Execute(ctx, o.ID, o.PlanDigest); e != nil || b.calls.Load() != 1 {
		t.Fatal(e, b.calls.Load())
	}
	if v, e := s2.Get(ctx, o.ID); e != nil || v.State != "succeeded" {
		t.Fatal(v, e)
	}
}
func TestStaleExpiryPolicyAndCrashFailClosed(t *testing.T) {
	ctx := context.Background()
	b := &actionFixture{}
	c := actionConfig(t, b)
	var advance atomic.Int64
	c.Now = func() time.Time { return time.Now().Add(time.Duration(advance.Load())) }
	s := mustOpen(t, c)
	o := prepareOK(t, s, "stale-key")
	approveOK(t, s, o)
	b.revision.Store(1)
	if _, e := s.Execute(ctx, o.ID, o.PlanDigest); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	o = prepareOK(t, s, "expire-key")
	advance.Add(int64(11 * time.Minute))
	if _, e := s.Approve(ctx, o.ID, o.PlanDigest); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	o = prepareOK(t, s, "crash-key")
	approveOK(t, s, o)
	s.mu.Lock()
	v := s.disk.Records[o.ID]
	v.Operation.State = "running"
	s.disk.Records[o.ID] = v
	if e := s.persist(); e != nil {
		t.Fatal(e)
	}
	s.mu.Unlock()
	s.Close()
	s = mustOpen(t, c)
	if v, e := s.Get(ctx, o.ID); e != nil || v.State != "uncertain" {
		t.Fatal(v, e)
	}
	if _, e := s.Execute(ctx, o.ID, o.PlanDigest); e != nil || b.calls.Load() != 0 {
		t.Fatal(e)
	}
	o = prepareOK(t, s, "policy-key")
	approveOK(t, s, o)
	s.Close()
	c.CredentialID = strings.Repeat("b", 64)
	s = mustOpen(t, c)
	if _, e := s.Execute(ctx, o.ID, o.PlanDigest); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	s.Close()
	foreign := c
	foreign.Identity = "other"
	if s, e := Open(foreign); e == nil {
		s.Close()
		t.Fatal("foreign store accepted")
	}
	raw, e := os.ReadFile(c.Path)
	if e != nil {
		t.Fatal(e)
	}
	raw[len(raw)/2] ^= 1
	if e = os.WriteFile(c.Path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	if s, e := Open(c); e == nil {
		s.Close()
		t.Fatal("tampered store accepted")
	}
}
func TestQueuedObservationPersistsAndLock(t *testing.T) {
	ctx := context.Background()
	b := &actionFixture{state: "queued"}
	c := actionConfig(t, b)
	s := mustOpen(t, c)
	if other, e := Open(c); e == nil {
		other.Close()
		t.Fatal("second writer accepted")
	}
	o := prepareOK(t, s, "queue-key")
	approveOK(t, s, o)
	if _, e := s.Execute(ctx, o.ID, o.PlanDigest); e != nil {
		t.Fatal(e)
	}
	if v := waitOperation(t, s, o.ID); v.State != "succeeded" {
		t.Fatal(v)
	}
	list, e := s.List(ctx, 10, "")
	if e != nil || len(list.Items) != 1 || list.Items[0].State != "succeeded" {
		t.Fatal(list, e)
	}
	s.Close()
	s = mustOpen(t, c)
	defer s.Close()
	if v, e := s.Get(ctx, o.ID); e != nil || v.State != "succeeded" || b.calls.Load() != 1 {
		t.Fatal(v, e)
	}
}

func TestApprovalCannotFollowChangedTargetOrScope(t *testing.T) {
	ctx := context.Background()
	b := &actionFixture{}
	c := actionConfig(t, b)
	c.Grants[1].Related = []string{"tgt_first", "tgt_second"}
	missing := c
	missing.Scopes = []string{ScopeMonitor, ScopeOperations}
	if other, e := Open(missing); e == nil {
		other.Close()
		t.Fatal("write action without scope")
	}
	s := mustOpen(t, c)
	defer s.Close()
	r := Request{Action: "submit_media", Object: "new:media", URL: "https://www.tiktok.com/@fixture/video/1"}
	o, e := s.Prepare(ctx, r, "changed-target-key")
	if e != nil {
		t.Fatal(e)
	}
	approveOK(t, s, o)
	if _, e = s.Approve(ctx, o.ID, o.PlanDigest); !errors.Is(e, ErrConflict) {
		t.Fatal("repeat approval accepted", e)
	}
	b.target.Store(1)
	if _, e = s.Execute(ctx, o.ID, o.PlanDigest); !errors.Is(e, ErrConflict) {
		t.Fatal("changed target accepted", e)
	}
	if b.calls.Load() != 0 {
		t.Fatal("changed target executed")
	}
}

func TestTaskControlScopeAndOwnerRequired(t *testing.T) {
	for action, scope := range map[string]string{"retry_task": ScopeTask, "redeliver_target": ScopeRedeliver, "resolve_task": ScopeResolve} {
		grants := []Grant{{Action: action, Objects: []string{"fixture"}}}
		if ValidatePolicy([]string{ScopeOperations}, grants) == nil {
			t.Fatal(action, "missing scope allowed")
		}
		if err := ValidatePolicy([]string{ScopeOperations, scope}, grants); err != nil {
			t.Fatal(err)
		}
		grants[0].Direct = true
		if ValidatePolicy([]string{ScopeOperations, scope}, grants) == nil {
			t.Fatal(action, "direct allowed")
		}
	}
}

type taskControlBackend struct{ *actionFixture }

func (taskControlBackend) Supports(a string) bool {
	return a == "retry_task" || a == "redeliver_target" || a == "resolve_task"
}

func TestTaskControlAuditReopen(t *testing.T) {
	for _, r := range []Request{{Action: "retry_task", Object: "fixture"}, {Action: "redeliver_target", Object: "fixture", Related: "tgt_a"}, {Action: "resolve_task", Object: "fixture", Related: "tgt_a", Name: "sent"}, {Action: "resolve_task", Object: "fixture", Name: "acknowledge"}} {
		b := &actionFixture{}
		cfg := actionConfig(t, b)
		cfg.Backend = taskControlBackend{b}
		def, _ := DefinitionFor(r.Action)
		cfg.Scopes = []string{ScopeOperations, def.Scope}
		cfg.Grants = []Grant{{Action: r.Action, Objects: []string{"fixture"}, Related: []string{"tgt_a"}}}
		s := mustOpen(t, cfg)
		op, e := s.Prepare(t.Context(), r, "stable-task-key")
		if e != nil || !op.Plan.RequiresApproval {
			t.Fatal(r.Action, e)
		}
		if _, e = s.Execute(t.Context(), op.ID, op.PlanDigest); !errors.Is(e, ErrForbidden) {
			t.Fatal(e)
		}
		approveOK(t, s, op)
		if _, e = s.Execute(t.Context(), op.ID, op.PlanDigest); e != nil {
			t.Fatal(e)
		}
		if waitOperation(t, s, op.ID).State != "succeeded" {
			t.Fatal(r.Action)
		}
		if e = s.Close(); e != nil {
			t.Fatal(e)
		}
		s = mustOpen(t, cfg)
		again, e := s.Prepare(t.Context(), r, "stable-task-key")
		if e != nil || again.ID != op.ID || again.ApprovedAt == nil || again.FinishedAt == nil || again.State != "succeeded" {
			t.Fatal("audit not restored", r.Action, e)
		}
		if _, e = s.Execute(t.Context(), op.ID, op.PlanDigest); e != nil || b.calls.Load() != 1 {
			t.Fatal("replayed", r.Action, e)
		}
		if e = s.Close(); e != nil {
			t.Fatal(e)
		}
	}
}
