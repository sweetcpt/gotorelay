package mcpaction

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Support is an explicit capability seam, not an assertion based on tool names.
type Support interface{ Supports(string) bool }

type Config struct {
	Path             string
	Owner            string
	Node             string
	Identity         string
	CredentialID     string
	Key              []byte
	Scopes           []string
	Grants           []Grant
	OwnerDirectMode  bool
	Backend          Backend
	ApprovalTTL      time.Duration
	ExecutionTimeout time.Duration
	Now              func() time.Time
}

type Capability struct {
	MediaPlatforms []string `json:"media_platforms,omitempty"`
	Definition
	Objects          []string `json:"objects"`
	Related          []string `json:"related"`
	RequiresApproval bool     `json:"requires_approval"`
	RequiresConfirm  bool     `json:"requires_confirm,omitempty"`
}
type Capabilities struct {
	Actions         []Capability `json:"actions"`
	PolicyVersion   string       `json:"policy_version"`
	ReadOperations  bool         `json:"read_operations"`
	OwnerDirectMode bool         `json:"owner_direct_mode,omitempty"`
}
type Operation struct {
	ID             string     `json:"operation_id"`
	Plan           Plan       `json:"plan"`
	PlanDigest     string     `json:"plan_digest"`
	State          string     `json:"state"`
	Owner          string     `json:"owner"`
	Node           string     `json:"node"`
	Identity       string     `json:"identity"`
	AcceptedAt     time.Time  `json:"accepted_at"`
	ExpiresAt      time.Time  `json:"expires_at"`
	ApprovedAt     *time.Time `json:"approved_at,omitempty"`
	ApprovalSource string     `json:"approval_source,omitempty"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	UpdatedAt      time.Time  `json:"updated_at"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
	Outcome        *Outcome   `json:"outcome,omitempty"`
}
type entry struct {
	Operation   Operation `json:"operation"`
	Request     Request   `json:"request"`
	RequestHash string    `json:"request_hash"`
	KeyHash     string    `json:"idempotency_key_hash"`
	PolicyHash  string    `json:"policy_hash"`
	Nonce       string    `json:"nonce"`
}
type OperationPage struct {
	Items      []Operation `json:"items"`
	NextCursor string      `json:"next_cursor,omitempty"`
	Limit      int         `json:"limit"`
}
type Service struct {
	mu         sync.Mutex
	cfg        Config
	grants     map[string]Grant
	policyHash string
	disk       diskState
	keys       map[string]string
	lock       *os.File
	active     bool
	closed     bool
	poisoned   bool
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
}

func Open(c Config) (*Service, error) {
	if len(c.Key) < 32 || !SafeID(c.Owner) || !SafeID(c.Node) || !SafeID(c.Identity) || !safeDigest(c.CredentialID) || c.Backend == nil || c.Path == "" || ValidatePolicyWithMode(c.Scopes, c.Grants, c.OwnerDirectMode) != nil {
		return nil, ErrInvalid
	}
	sup, ok := c.Backend.(Support)
	if !ok {
		return nil, ErrInvalid
	}
	if c.OwnerDirectMode && len(c.Grants) == 0 {
		scopeSet := map[string]bool{}
		for _, sc := range c.Scopes {
			scopeSet[sc] = true
		}
		for action, def := range definitions {
			if scopeSet[def.Scope] && sup.Supports(action) {
				c.Grants = append(c.Grants, Grant{
					Action:  action,
					Objects: []string{"*"},
					Related: []string{"*"},
					Direct:  true,
				})
			}
		}
	}
	for _, g := range c.Grants {
		if !sup.Supports(g.Action) {
			return nil, ErrUnsupported
		}
	}
	if c.ApprovalTTL == 0 {
		c.ApprovalTTL = 10 * time.Minute
	}
	if c.ApprovalTTL < time.Second || c.ApprovalTTL > 30*time.Minute {
		return nil, ErrInvalid
	}
	if c.ExecutionTimeout == 0 {
		c.ExecutionTimeout = 2 * time.Minute
	}
	if c.ExecutionTimeout < time.Second || c.ExecutionTimeout > 5*time.Minute {
		return nil, ErrInvalid
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	c.Grants = copyGrants(c.Grants)
	c.Scopes = append([]string{}, c.Scopes...)
	sort.Strings(c.Scopes)
	c.Key = append([]byte{}, c.Key...)
	c.Path = filepath.Clean(c.Path)
	l, e := openStoreLock(c.Path + ".lock")
	if e != nil {
		return nil, e
	}
	initial := diskState{Version: 1, Owner: c.Owner, Node: c.Node, Identity: c.Identity, Records: map[string]entry{}}
	data, e := loadStore(c.Path, c.Key, initial)
	if e != nil {
		l.Close()
		return nil, e
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{cfg: c, grants: map[string]Grant{}, disk: data, keys: map[string]string{}, lock: l, ctx: ctx, cancel: cancel}
	for _, g := range c.Grants {
		s.grants[g.Action] = g
	}
	policyInputs := []any{PolicyVersion, c.Owner, c.Node, c.Identity, c.CredentialID, c.Scopes, c.Grants}
	if c.OwnerDirectMode {
		policyInputs = append(policyInputs, "owner_direct_mode")
	}
	s.policyHash = macHex(c.Key, "policy", policyInputs)
	recovered := false
	for id, v := range s.disk.Records {
		if id != v.Operation.ID || !SafeID(id) || !safeDigest(v.KeyHash) || !sameMAC(v.RequestHash, s.requestHash(v.Request)) || !sameMAC(v.Operation.PlanDigest, s.digest(v)) || s.keys[v.KeyHash] != "" {
			s.Close()
			return nil, ErrUnavailable
		}
		s.keys[v.KeyHash] = id
		if v.Operation.State == "running" {
			now := s.now()
			v.Operation.State = "uncertain"
			v.Operation.UpdatedAt = now
			v.Operation.FinishedAt = &now
			v.Operation.Outcome = &Outcome{State: "uncertain", ErrorCode: "interrupted_execution", Evidence: "execution_claim_persisted_outcome_unknown"}
			s.disk.Records[id] = v
			recovered = true
		}
	}
	if recovered {
		if e = s.persist(); e != nil {
			s.Close()
			return nil, e
		}
	}
	return s, nil
}
func (s *Service) now() time.Time { return s.cfg.Now().UTC() }
func (s *Service) ready() error {
	if s.closed || s.poisoned {
		return ErrUnavailable
	}
	return nil
}
func (s *Service) persist() error {
	if e := saveStore(s.cfg.Path, s.cfg.Key, s.disk); e != nil {
		s.poisoned = true
		return ErrUnavailable
	}
	return nil
}
func (s *Service) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
	return s.lock.Close()
}
func (s *Service) requestHash(r Request) string { return macHex(s.cfg.Key, "request", r) }
func (s *Service) keyHash(key string) string {
	return macHex(s.cfg.Key, "idempotency", []string{s.cfg.Owner, s.cfg.Node, s.cfg.Identity, key})
}
func (s *Service) digest(e entry) string {
	o := e.Operation
	return macHex(s.cfg.Key, "approval", []any{o.ID, o.Owner, o.Node, o.Identity, e.RequestHash, e.KeyHash, e.PolicyHash, e.Nonce, o.Plan, o.ExpiresAt})
}
func randomID(prefix string) (string, error) {
	b := make([]byte, 24)
	if _, e := rand.Read(b); e != nil {
		return "", ErrUnavailable
	}
	return prefix + hex.EncodeToString(b), nil
}

func (s *Service) grant(r Request) (Grant, Definition, error) {
	if e := ValidateRequest(r); e != nil {
		return Grant{}, Definition{}, e
	}
	g, ok := s.grants[r.Action]
	d, _ := DefinitionFor(r.Action)
	if !ok || !matchesGrantValue(g.Objects, r.Object) || !s.cfg.Backend.(Support).Supports(r.Action) {
		return Grant{}, Definition{}, ErrForbidden
	}
	if r.Related != "" && !matchesGrantValue(g.Related, r.Related) {
		return Grant{}, Definition{}, ErrForbidden
	}
	for _, t := range r.Targets {
		if !matchesGrantValue(g.Related, t) {
			return Grant{}, Definition{}, ErrForbidden
		}
	}
	return g, d, nil
}
func (s *Service) Capabilities() Capabilities {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := Capabilities{Actions: []Capability{}, PolicyVersion: PolicyVersion, ReadOperations: !s.closed && !s.poisoned, OwnerDirectMode: s.cfg.OwnerDirectMode}
	if s.ready() != nil {
		return out
	}
	for _, g := range s.cfg.Grants {
		if !s.cfg.Backend.(Support).Supports(g.Action) {
			continue
		}
		d, _ := DefinitionFor(g.Action)
		requiresApproval := !g.Direct && !s.cfg.OwnerDirectMode
		cap := Capability{Definition: d, Objects: append([]string{}, g.Objects...), Related: append([]string{}, g.Related...), RequiresApproval: requiresApproval, RequiresConfirm: RequiresConfirm(g.Action)}
		if g.Action == "submit_media" {
			if b, ok := s.cfg.Backend.(interface{ MediaPlatforms() []string }); ok {
				cap.MediaPlatforms = b.MediaPlatforms()
			}
		}
		out.Actions = append(out.Actions, cap)
	}
	return out
}
func (s *Service) preview(ctx context.Context, r Request) (Plan, error) {
	g, d, e := s.grant(r)
	if e != nil {
		return Plan{}, e
	}
	if e = ctx.Err(); e != nil {
		return Plan{}, e
	}
	p, e := s.cfg.Backend.Preview(ctx, r)
	if e != nil {
		return Plan{}, e
	}
	// The backend can supply business evidence but never lower risk or choose scope.
	if p.Action != "" && p.Action != r.Action || p.Object != "" && p.Object != r.Object || p.Revision == "" || len(p.Revision) > 256 || !SafeID(p.Revision) || len(p.Changes) > 32 || len(p.Targets) > 32 || p.Effect == "" || len(p.Effect) > 256 {
		return Plan{}, ErrUnavailable
	}
	p.Action = r.Action
	p.Object = r.Object
	p.Scope = d.Scope
	p.Risk = d.Risk
	p.RequiresApproval = !g.Direct && !s.cfg.OwnerDirectMode
	p.PolicyVersion = PolicyVersion
	if p.Changes == nil {
		p.Changes = []Change{}
	}
	if p.Targets == nil {
		p.Targets = []Target{}
	}
	for _, c := range p.Changes {
		if !SafeID(c.Field) || len(c.Before) > 1024 || len(c.After) > 1024 || strings.ContainsAny(c.Before+c.After, "\r\n\x00") {
			return Plan{}, ErrUnavailable
		}
	}
	for _, t := range p.Targets {
		if !SafeID(t.Alias) || !SafeID(t.Platform) || len(t.DisplayName) > 240 || strings.ContainsAny(t.DisplayName, "\r\n\x00") {
			return Plan{}, ErrUnavailable
		}
		if !matchesGrantValue(g.Related, t.Alias) && t.Alias != r.Object {
			return Plan{}, ErrForbidden
		}
	}
	return p, nil
}
func (s *Service) Preview(ctx context.Context, r Request) (Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(); e != nil {
		return Plan{}, e
	}
	return s.preview(ctx, r)
}
func (s *Service) Prepare(ctx context.Context, r Request, key string) (Operation, error) {
	if !SafeID(key) || len(key) < 8 || len(key) > 128 {
		return Operation{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(); e != nil {
		return Operation{}, e
	}
	if _, _, e := s.grant(r); e != nil {
		return Operation{}, e
	}
	h := s.keyHash(key)
	rh := s.requestHash(r)
	if id := s.keys[h]; id != "" {
		v := s.disk.Records[id]
		if !sameMAC(v.RequestHash, rh) || !sameMAC(v.PolicyHash, s.policyHash) {
			return Operation{}, ErrConflict
		}
		if e := s.authorizeEntry(v); e != nil {
			return Operation{}, e
		}
		return s.view(v), nil
	}
	if len(s.disk.Records) >= maxOperations {
		return Operation{}, ErrUnavailable
	}
	b, _ := json.Marshal(r)
	var copyRequest Request
	if json.Unmarshal(b, &copyRequest) != nil {
		return Operation{}, ErrInvalid
	}
	r = copyRequest
	plan, e := s.preview(ctx, r)
	if e != nil {
		return Operation{}, e
	}
	id, e := randomID("op_")
	if e != nil {
		return Operation{}, e
	}
	nonce, e := randomID("n_")
	if e != nil {
		return Operation{}, e
	}
	now := s.now()
	st := "awaiting_approval"
	if !plan.RequiresApproval {
		st = "prepared"
	}
	o := Operation{ID: id, Plan: plan, State: st, Owner: s.cfg.Owner, Node: s.cfg.Node, Identity: s.cfg.Identity, AcceptedAt: now, UpdatedAt: now, ExpiresAt: now.Add(s.cfg.ApprovalTTL)}
	v := entry{Operation: o, Request: r, RequestHash: rh, KeyHash: h, PolicyHash: s.policyHash, Nonce: nonce}
	v.Operation.PlanDigest = s.digest(v)
	s.disk.Records[id] = v
	s.keys[h] = id
	if e = s.persist(); e != nil {
		return Operation{}, e
	}
	return s.view(v), nil
}
func (s *Service) authorizeEntry(v entry) error {
	g, _, e := s.grant(v.Request)
	if e != nil {
		return e
	}
	for _, t := range v.Operation.Plan.Targets {
		if !matchesGrantValue(g.Related, t.Alias) && t.Alias != v.Request.Object {
			return ErrForbidden
		}
	}
	return nil
}
func (s *Service) lookup(id string) (entry, error) {
	if !SafeID(id) || !strings.HasPrefix(id, "op_") {
		return entry{}, ErrInvalid
	}
	v, ok := s.disk.Records[id]
	if !ok {
		return entry{}, ErrMissing
	}
	if e := s.authorizeEntry(v); e != nil {
		return entry{}, ErrMissing
	}
	return v, nil
}
func (s *Service) view(v entry) Operation {
	o := v.Operation
	// Copy so a caller cannot mutate the persistent entry through an exported DTO.
	var out Operation
	if b, err := json.Marshal(o); err != nil {
		log.Printf("[mcpaction] marshal operation view failed: %v", err)
		out = o
	} else if err := json.Unmarshal(b, &out); err != nil {
		log.Printf("[mcpaction] unmarshal operation view failed: %v", err)
		out = o
	}
	if (out.State == "awaiting_approval" || out.State == "approved" || out.State == "prepared") && (!s.now().Before(out.ExpiresAt) || !sameMAC(v.PolicyHash, s.policyHash)) {
		out.State = "expired"
	}
	return out
}
func (s *Service) validatePlan(ctx context.Context, v entry, digest string) error {
	if !sameMAC(v.Operation.PlanDigest, digest) || !sameMAC(v.Operation.PlanDigest, s.digest(v)) || !sameMAC(v.PolicyHash, s.policyHash) || !s.now().Before(v.Operation.ExpiresAt) {
		return ErrConflict
	}
	current, e := s.preview(ctx, v.Request)
	if e != nil {
		return e
	}
	if !sameMAC(macHex(s.cfg.Key, "plan", current), macHex(s.cfg.Key, "plan", v.Operation.Plan)) {
		return ErrConflict
	}
	return nil
}

// Approve is only callable from the independent trusted owner endpoint. It is
// not registered as a model tool. The exact persisted digest is required.
func (s *Service) Approve(ctx context.Context, id, digest string) (Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(); e != nil {
		return Operation{}, e
	}
	v, e := s.lookup(id)
	if e != nil {
		return Operation{}, e
	}
	if v.Operation.State != "awaiting_approval" || !v.Operation.Plan.RequiresApproval {
		return Operation{}, ErrConflict
	}
	if e = s.validatePlan(ctx, v, digest); e != nil {
		return Operation{}, e
	}
	now := s.now()
	v.Operation.ApprovedAt = &now
	v.Operation.ApprovalSource = "local_owner_credential"
	v.Operation.State = "approved"
	v.Operation.UpdatedAt = now
	s.disk.Records[id] = v
	if e = s.persist(); e != nil {
		return Operation{}, e
	}
	return s.view(v), nil
}

// Reject permanently consumes a pending approval; it cannot later be executed.
func (s *Service) Reject(id, digest string) (Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(); e != nil {
		return Operation{}, e
	}
	v, e := s.lookup(id)
	if e != nil {
		return Operation{}, e
	}
	if (v.Operation.State != "awaiting_approval" && v.Operation.State != "approved" && v.Operation.State != "prepared") || !sameMAC(v.Operation.PlanDigest, digest) {
		return Operation{}, ErrConflict
	}
	now := s.now()
	v.Operation.State = "blocked"
	v.Operation.UpdatedAt = now
	v.Operation.FinishedAt = &now
	v.Operation.ApprovalSource = "local_owner_rejected"
	v.Operation.Outcome = &Outcome{State: "blocked", ErrorCode: "owner_rejected"}
	s.disk.Records[id] = v
	if e = s.persist(); e != nil {
		return Operation{}, e
	}
	return s.view(v), nil
}

// Execute persists the claim (which consumes approval) before starting exactly
// one local worker. The HTTP response only means accepted, not delivered.
// Retrying the same ID/digest never invokes Apply a second time.
func (s *Service) Execute(ctx context.Context, id, digest string) (Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ready(); e != nil {
		return Operation{}, e
	}
	v, e := s.lookup(id)
	if e != nil {
		return Operation{}, e
	}
	if !sameMAC(v.Operation.PlanDigest, digest) {
		return Operation{}, ErrConflict
	}
	switch v.Operation.State {
	case "running", "queued", "succeeded", "failed", "blocked", "uncertain":
		return s.view(v), nil
	case "awaiting_approval":
		return Operation{}, ErrForbidden
	case "prepared":
		if v.Operation.Plan.RequiresApproval {
			return Operation{}, ErrForbidden
		}
	case "approved":
		if v.Operation.ApprovedAt == nil || !v.Operation.Plan.RequiresApproval {
			return Operation{}, ErrForbidden
		}
	default:
		return Operation{}, ErrConflict
	}
	if s.active {
		return Operation{}, ErrBlocked
	}
	if e = s.validatePlan(ctx, v, digest); e != nil {
		return Operation{}, e
	}
	now := s.now()
	if v.Operation.Plan.Risk == RiskProbe {
		for _, prior := range s.disk.Records {
			if prior.Operation.ID == v.Operation.ID || prior.Operation.Plan.Risk != RiskProbe || prior.Operation.StartedAt == nil {
				continue
			}
			until := prior.Operation.StartedAt.Add(time.Minute)
			if prior.Operation.Outcome != nil && prior.Operation.Outcome.NextAllowedAt.After(until) {
				until = prior.Operation.Outcome.NextAllowedAt
			}
			if now.Before(until) {
				v.Operation.State = "blocked"
				v.Operation.UpdatedAt = now
				v.Operation.FinishedAt = &now
				v.Operation.Outcome = &Outcome{State: "blocked", ErrorCode: "probe_cooldown", NextAllowedAt: until}
				s.disk.Records[id] = v
				if e = s.persist(); e != nil {
					return Operation{}, e
				}
				return s.view(v), nil
			}
		}
	}
	v.Operation.State = "running"
	v.Operation.StartedAt = &now
	v.Operation.UpdatedAt = now
	if !v.Operation.Plan.RequiresApproval {
		v.Operation.ApprovalSource = "trusted_direct_policy"
	}
	s.disk.Records[id] = v
	if e = s.persist(); e != nil {
		return Operation{}, e
	}
	s.active = true
	s.wg.Add(1)
	go s.run(v)
	return s.view(v), nil
}

// DirectExecute executes an action in one step when OwnerDirectMode is enabled.
// High-impact actions (redeliver_target, cancel_task) still require confirm=true;
// without it, DirectExecute returns a non-mutating confirmation_required preview.
func (s *Service) DirectExecute(ctx context.Context, r Request, key string, confirm bool) (Operation, error) {
	if key != "" && (!SafeID(key) || len(key) < 8 || len(key) > 128) {
		return Operation{}, ErrInvalid
	}
	s.mu.Lock()
	if e := s.ready(); e != nil {
		s.mu.Unlock()
		return Operation{}, e
	}
	if !s.cfg.OwnerDirectMode {
		s.mu.Unlock()
		return Operation{}, ErrForbidden
	}
	if _, _, e := s.grant(r); e != nil {
		s.mu.Unlock()
		return Operation{}, e
	}
	rh := s.requestHash(r)
	if key != "" {
		h := s.keyHash(key)
		if id := s.keys[h]; id != "" {
			v := s.disk.Records[id]
			if !sameMAC(v.RequestHash, rh) || !sameMAC(v.PolicyHash, s.policyHash) {
				s.mu.Unlock()
				return Operation{}, ErrConflict
			}
			if e := s.authorizeEntry(v); e != nil {
				s.mu.Unlock()
				return Operation{}, e
			}
			out := s.view(v)
			s.mu.Unlock()
			return out, nil
		}
	}
	b, _ := json.Marshal(r)
	var copyRequest Request
	if json.Unmarshal(b, &copyRequest) != nil {
		s.mu.Unlock()
		return Operation{}, ErrInvalid
	}
	r = copyRequest
	plan, e := s.preview(ctx, r)
	if e != nil {
		s.mu.Unlock()
		return Operation{}, e
	}
	if RequiresConfirm(r.Action) && !confirm {
		now := s.now()
		out := Operation{
			Plan:       plan,
			State:      "confirmation_required",
			Owner:      s.cfg.Owner,
			Node:       s.cfg.Node,
			Identity:   s.cfg.Identity,
			AcceptedAt: now,
			UpdatedAt:  now,
			Outcome: &Outcome{
				State:     "blocked",
				ErrorCode: "confirmation_required",
				Evidence:  "pass_confirm_true_to_execute",
			},
		}
		s.mu.Unlock()
		return out, nil
	}
	if s.active {
		s.mu.Unlock()
		return Operation{}, ErrBlocked
	}
	if len(s.disk.Records) >= maxOperations {
		s.mu.Unlock()
		return Operation{}, ErrUnavailable
	}
	if key == "" {
		key, e = randomID("direct_")
		if e != nil {
			s.mu.Unlock()
			return Operation{}, e
		}
	}
	h := s.keyHash(key)
	id, e := randomID("op_")
	if e != nil {
		s.mu.Unlock()
		return Operation{}, e
	}
	nonce, e := randomID("n_")
	if e != nil {
		s.mu.Unlock()
		return Operation{}, e
	}
	now := s.now()
	if plan.Risk == RiskProbe {
		for _, prior := range s.disk.Records {
			if prior.Operation.Plan.Risk != RiskProbe || prior.Operation.StartedAt == nil {
				continue
			}
			until := prior.Operation.StartedAt.Add(time.Minute)
			if prior.Operation.Outcome != nil && prior.Operation.Outcome.NextAllowedAt.After(until) {
				until = prior.Operation.Outcome.NextAllowedAt
			}
			if now.Before(until) {
				approvedAt := now
				o := Operation{
					ID:             id,
					Plan:           plan,
					State:          "blocked",
					Owner:          s.cfg.Owner,
					Node:           s.cfg.Node,
					Identity:       s.cfg.Identity,
					AcceptedAt:     now,
					ExpiresAt:      now.Add(s.cfg.ApprovalTTL),
					ApprovedAt:     &approvedAt,
					ApprovalSource: "owner_direct_mode",
					UpdatedAt:      now,
					FinishedAt:     &now,
					Outcome:        &Outcome{State: "blocked", ErrorCode: "probe_cooldown", NextAllowedAt: until},
				}
				v := entry{Operation: o, Request: r, RequestHash: rh, KeyHash: h, PolicyHash: s.policyHash, Nonce: nonce}
				v.Operation.PlanDigest = s.digest(v)
				s.disk.Records[id] = v
				s.keys[h] = id
				if e = s.persist(); e != nil {
					s.mu.Unlock()
					return Operation{}, e
				}
				out := s.view(v)
				s.mu.Unlock()
				return out, nil
			}
		}
	}
	approvedAt := now
	approvalSource := "owner_direct_mode"
	if RequiresConfirm(r.Action) {
		approvalSource = "owner_direct_confirmed"
	}
	o := Operation{
		ID:             id,
		Plan:           plan,
		State:          "running",
		Owner:          s.cfg.Owner,
		Node:           s.cfg.Node,
		Identity:       s.cfg.Identity,
		AcceptedAt:     now,
		ExpiresAt:      now.Add(s.cfg.ApprovalTTL),
		ApprovedAt:     &approvedAt,
		ApprovalSource: approvalSource,
		StartedAt:      &now,
		UpdatedAt:      now,
	}
	v := entry{Operation: o, Request: r, RequestHash: rh, KeyHash: h, PolicyHash: s.policyHash, Nonce: nonce}
	v.Operation.PlanDigest = s.digest(v)
	s.disk.Records[id] = v
	s.keys[h] = id
	if e = s.persist(); e != nil {
		s.mu.Unlock()
		return Operation{}, e
	}
	s.active = true
	s.wg.Add(1)
	s.mu.Unlock()

	s.run(v)

	s.mu.Lock()
	updated := s.disk.Records[id]
	out := s.view(updated)
	s.mu.Unlock()
	return out, nil
}
func (s *Service) run(v entry) {
	defer s.wg.Done()
	ctx, cancel := context.WithTimeout(s.ctx, s.cfg.ExecutionTimeout)
	defer cancel()
	out, e := func() (out Outcome, e error) {
		defer func() {
			if recover() != nil {
				out = Outcome{}
				e = ErrUncertain
			}
		}()
		return s.cfg.Backend.Apply(ctx, v.Request, v.Operation.Plan, v.Operation.ID)
	}()
	if e != nil {
		switch {
		case errors.Is(e, ErrConflict), errors.Is(e, ErrBlocked), errors.Is(e, ErrForbidden), errors.Is(e, ErrUnsupported), errors.Is(e, ErrMissing), errors.Is(e, ErrUnavailable), errors.Is(e, ErrInvalid):
			out.State = "blocked"
			out.ErrorCode = "business_gate_rejected"
		default:
			out.State = "uncertain"
			out.ErrorCode = "execution_outcome_unknown"
		}
	}
	if ctx.Err() != nil && out.State != "succeeded" && out.State != "queued" {
		out.State = "uncertain"
		out.ErrorCode = "execution_outcome_unknown"
	}
	out = safeOutcome(out)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active = false
	now := s.now()
	v.Operation.State = out.State
	v.Operation.Outcome = &out
	v.Operation.UpdatedAt = now
	if out.State != "queued" && out.State != "running" {
		v.Operation.FinishedAt = &now
	}
	// If persistence fails, do not give a second chance to execute. The durable
	// on-disk running claim will become uncertain on restart.
	s.disk.Records[v.Operation.ID] = v
	_ = s.persist()
}
func safeOutcome(o Outcome) Outcome {
	if !o.Scan.Valid() {
		o.Scan = nil
		o.State = "uncertain"
		o.ErrorCode = "python_result_invalid"
	}
	switch o.State {
	case "queued", "succeeded", "failed", "blocked", "uncertain", "running":
	default:
		o.State = "uncertain"
		o.ErrorCode = "execution_outcome_unknown"
	}
	if o.State == "uncertain" {
		o.Retryable = false
	}
	if o.TaskID != "" && !SafeID(o.TaskID) {
		o.TaskID = ""
	}
	if o.Object != "" && !SafeID(o.Object) {
		o.Object = ""
	}
	// Evidence/error codes are machine labels, not raw messages.
	if o.Evidence != "" && !SafeID(o.Evidence) {
		o.Evidence = ""
	}
	if o.ErrorCode != "" && !SafeID(o.ErrorCode) {
		o.ErrorCode = "execution_outcome_unknown"
	}
	return o
}
func (s *Service) observe(ctx context.Context, o Operation) Operation {
	if o.Outcome == nil || o.State != "queued" && o.State != "running" {
		return o
	}
	if o.Outcome.TaskID == "" {
		return o
	}
	b, ok := s.cfg.Backend.(Observer)
	if !ok {
		return o
	}
	out, e := b.Observe(ctx, *o.Outcome)
	if e != nil {
		return o
	}
	out = safeOutcome(out)
	if out.TaskID != o.Outcome.TaskID {
		return o
	}
	// Observation is read-only; retain the actual execution claim and do not
	// invent timestamps of external success.
	o.Outcome = &out
	o.State = out.State
	if out.BusinessUpdatedAt.After(o.UpdatedAt) {
		o.UpdatedAt = out.BusinessUpdatedAt
	}
	if (o.State == "succeeded" || o.State == "failed" || o.State == "uncertain" || o.State == "blocked") && !out.BusinessFinishedAt.IsZero() {
		t := out.BusinessFinishedAt
		o.FinishedAt = &t
	}
	return o
}

// Peek observes existing execution evidence without persisting or replaying an operation.
func (s *Service) Peek(ctx context.Context, id string) (Operation, error) {
	s.mu.Lock()
	if e := s.ready(); e != nil {
		s.mu.Unlock()
		return Operation{}, e
	}
	v, e := s.lookup(id)
	if e != nil {
		s.mu.Unlock()
		return Operation{}, e
	}
	o := s.view(v)
	s.mu.Unlock()
	return s.observe(ctx, o), nil
}
func (s *Service) Get(ctx context.Context, id string) (Operation, error) {
	s.mu.Lock()
	if e := s.ready(); e != nil {
		s.mu.Unlock()
		return Operation{}, e
	}
	v, e := s.lookup(id)
	if e != nil {
		s.mu.Unlock()
		return Operation{}, e
	}
	o := s.view(v)
	s.mu.Unlock()
	observed := s.observe(ctx, o)
	// Commit only a terminal observation for the same accepted task, never replay.
	if observed.State != o.State && observed.Outcome != nil && observed.State != "queued" && observed.State != "running" {
		s.mu.Lock()
		defer s.mu.Unlock()
		current, ok := s.disk.Records[id]
		if ok && current.Operation.UpdatedAt.Equal(o.UpdatedAt) && (current.Operation.State == "queued" || current.Operation.State == "running") {
			if observed.FinishedAt == nil {
				now := s.now()
				observed.FinishedAt = &now
			}
			observed.UpdatedAt = s.now()
			current.Operation = observed
			s.disk.Records[id] = current
			if e := s.persist(); e != nil {
				return Operation{}, e
			}
		}
	}
	return observed, nil
}
func (s *Service) List(ctx context.Context, limit int, cursor string) (OperationPage, error) {
	if limit == 0 {
		limit = 20
	}
	if limit < 1 || limit > 100 || len(cursor) > 512 {
		return OperationPage{}, ErrInvalid
	}
	s.mu.Lock()
	if e := s.ready(); e != nil {
		s.mu.Unlock()
		return OperationPage{}, e
	}
	type pageCursor struct {
		ID    string `json:"id"`
		Limit int    `json:"limit"`
		Exp   int64  `json:"exp"`
	}
	start := pageCursor{}
	if cursor != "" {
		parts := strings.Split(cursor, ".")
		if len(parts) != 2 || !sameMAC(parts[1], macHex(s.cfg.Key, "operation-page", []string{s.policyHash, parts[0]})) {
			s.mu.Unlock()
			return OperationPage{}, ErrInvalid
		}
		b, e := hex.DecodeString(parts[0])
		if e != nil || json.Unmarshal(b, &start) != nil || start.Limit != limit || s.now().Unix() >= start.Exp {
			s.mu.Unlock()
			return OperationPage{}, ErrInvalid
		}
	}
	rows := []Operation{}
	for _, v := range s.disk.Records {
		if s.authorizeEntry(v) == nil {
			rows = append(rows, s.view(v))
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].AcceptedAt.Equal(rows[j].AcceptedAt) {
			return rows[i].ID > rows[j].ID
		}
		return rows[i].AcceptedAt.After(rows[j].AcceptedAt)
	})
	offset := 0
	if start.ID != "" {
		found := false
		for i, x := range rows {
			if x.ID == start.ID {
				offset = i + 1
				found = true
				break
			}
		}
		if !found {
			s.mu.Unlock()
			return OperationPage{}, ErrInvalid
		}
	}
	end := offset + limit
	if end > len(rows) {
		end = len(rows)
	}
	out := OperationPage{Items: append([]Operation{}, rows[offset:end]...), Limit: limit}
	if end < len(rows) {
		b, _ := json.Marshal(pageCursor{ID: rows[end-1].ID, Limit: limit, Exp: s.now().Add(5 * time.Minute).Unix()})
		token := hex.EncodeToString(b)
		out.NextCursor = token + "." + macHex(s.cfg.Key, "operation-page", []string{s.policyHash, token})
	}
	s.mu.Unlock()
	// List intentionally reports the persisted operation result, not unbounded
	// N additional task queries. Get is the explicit business-result observation.
	return out, ctx.Err()
}
func (s *Service) String() string {
	return fmt.Sprintf("MCP action service (%s/%s)", s.cfg.Owner, s.cfg.Node)
}
