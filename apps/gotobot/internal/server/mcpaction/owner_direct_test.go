package mcpaction

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type ownerDirectFixture struct {
	calls      atomic.Int64
	previewErr error
}

func (f *ownerDirectFixture) Supports(a string) bool {
	switch a {
	case "submit_media", "rename_person", "redeliver_target", "cancel_task":
		return true
	default:
		return false
	}
}

func (f *ownerDirectFixture) Preview(_ context.Context, r Request) (Plan, error) {
	if f.previewErr != nil {
		return Plan{}, f.previewErr
	}
	targets := []Target{}
	if r.Action == "submit_media" || r.Action == "redeliver_target" {
		targets = append(targets, Target{Alias: "tgt_any", Platform: "telegram", Required: true})
	}
	return Plan{
		Action:   r.Action,
		Object:   r.Object,
		Revision: "rev_1",
		Changes:  []Change{{Field: "state", Before: "old", After: "new"}},
		Targets:  targets,
		Effect:   "owner direct fixture change",
	}, nil
}

func (f *ownerDirectFixture) Apply(_ context.Context, r Request, _ Plan, _ string) (Outcome, error) {
	f.calls.Add(1)
	return Outcome{State: "succeeded", Object: r.Object, Evidence: "applied_direct"}, nil
}

func openOwnerDirectService(t *testing.T, f *ownerDirectFixture, grants []Grant) *Service {
	t.Helper()
	s, err := Open(Config{
		Path:            filepath.Join(t.TempDir(), "ops.json"),
		Owner:           "owner",
		Node:            "node",
		Identity:        "operator",
		CredentialID:    strings.Repeat("b", 64),
		Key:             []byte(strings.Repeat("k", 32)),
		Scopes:          []string{ScopeOperations, ScopeTask, ScopeRedeliver, ScopeMonitor},
		Grants:          grants,
		OwnerDirectMode: true,
		Backend:         f,
	})
	if err != nil {
		t.Fatalf("Open owner direct service: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestOwnerDirectModeRoutineWriteExecutesInOneStep(t *testing.T) {
	f := &ownerDirectFixture{}
	s := openOwnerDirectService(t, f, nil) // empty grants auto-expand with wildcard

	caps := s.Capabilities()
	if !caps.OwnerDirectMode {
		t.Fatal("expected Capabilities.OwnerDirectMode=true")
	}
	foundRedeliver := false
	foundCancel := false
	for _, c := range caps.Actions {
		if c.RequiresApproval {
			t.Fatalf("action %s should not require two-step approval in owner direct mode", c.Action)
		}
		if c.Action == "redeliver_target" {
			foundRedeliver = true
			if !c.RequiresConfirm {
				t.Fatal("redeliver_target must report RequiresConfirm=true")
			}
		}
		if c.Action == "cancel_task" {
			foundCancel = true
			if !c.RequiresConfirm {
				t.Fatal("cancel_task must report RequiresConfirm=true")
			}
		}
		if c.Action == "submit_media" && c.RequiresConfirm {
			t.Fatal("submit_media must not require confirm=true")
		}
	}
	if !foundRedeliver || !foundCancel {
		t.Fatalf("expected auto-expanded capabilities to include redeliver_target and cancel_task, got %+v", caps.Actions)
	}

	req := Request{Action: "submit_media", Object: "new:media", URL: "https://x.com/test/status/12345"}
	op, err := s.DirectExecute(context.Background(), req, "direct-key-0001", false)
	if err != nil {
		t.Fatalf("DirectExecute routine write: %v", err)
	}
	if op.State != "succeeded" || op.ApprovalSource != "owner_direct_mode" {
		t.Fatalf("unexpected operation result: state=%q approval_source=%q", op.State, op.ApprovalSource)
	}
	if f.calls.Load() != 1 {
		t.Fatalf("expected 1 Apply call, got %d", f.calls.Load())
	}

	// Idempotent replay must not re-execute Apply.
	op2, err := s.DirectExecute(context.Background(), req, "direct-key-0001", false)
	if err != nil {
		t.Fatalf("DirectExecute idempotent replay: %v", err)
	}
	if op2.ID != op.ID || f.calls.Load() != 1 {
		t.Fatalf("idempotent replay re-executed: id=%q vs %q calls=%d", op2.ID, op.ID, f.calls.Load())
	}
}

func TestOwnerDirectModeConfirmGateForRedeliverAndCancel(t *testing.T) {
	f := &ownerDirectFixture{}
	s := openOwnerDirectService(t, f, nil)

	for _, req := range []Request{
		{Action: "redeliver_target", Object: "task-123", Related: "tgt_any"},
		{Action: "cancel_task", Object: "task-456"},
	} {
		// Without confirm=true -> blocked preview, zero side effect.
		op, err := s.DirectExecute(context.Background(), req, "", false)
		if err != nil {
			t.Fatalf("%s without confirm returned err: %v", req.Action, err)
		}
		if op.State != "confirmation_required" || op.Outcome == nil || op.Outcome.ErrorCode != "confirmation_required" {
			t.Fatalf("%s expected confirmation_required, got state=%q outcome=%+v", req.Action, op.State, op.Outcome)
		}
		if f.calls.Load() != 0 {
			t.Fatalf("%s must not invoke Apply without confirm=true", req.Action)
		}

		// With confirm=true -> executes and records owner_direct_confirmed.
		op, err = s.DirectExecute(context.Background(), req, "", true)
		if err != nil {
			t.Fatalf("%s with confirm=true failed: %v", req.Action, err)
		}
		if op.State != "succeeded" || op.ApprovalSource != "owner_direct_confirmed" {
			t.Fatalf("%s expected succeeded/owner_direct_confirmed, got state=%q source=%q", req.Action, op.State, op.ApprovalSource)
		}
		f.calls.Store(0)
	}
}

func TestOwnerDirectModePreservesBusinessGateAndRejectsWhenDisabled(t *testing.T) {
	f := &ownerDirectFixture{previewErr: ErrBlocked}
	s := openOwnerDirectService(t, f, nil)

	_, err := s.DirectExecute(context.Background(), Request{Action: "redeliver_target", Object: "task-123", Related: "tgt_any"}, "", true)
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("expected ErrBlocked from business preview gate, got %v", err)
	}

	// Non-owner-direct service must reject DirectExecute.
	regular := mustOpen(t, actionConfig(t, &actionFixture{}))
	t.Cleanup(func() { _ = regular.Close() })
	_, err = regular.DirectExecute(context.Background(), renameRequest(), "", true)
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden when OwnerDirectMode=false, got %v", err)
	}
}
