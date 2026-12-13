package ops

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gotobot/internal/server/mcpaction"
	"gotobot/internal/config/site"
	"gotobot/internal/scheduler/tasks"
)

const pythonControlMaxFile = 64 << 10

type PythonMonitorControlConfig struct {
	Enabled      bool
	Directory    string
	Owner        string
	HMACKey      string
	RequestTTL   time.Duration
	HeartbeatTTL time.Duration
	ResultWait   time.Duration
}

type PythonMonitorControl struct {
	cfg PythonMonitorControlConfig
	now func() time.Time
}

type pythonControlEnvelope struct {
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}

type PythonMonitorSourceStatus struct {
	Platform        string  `json:"platform"`
	Stream          string  `json:"stream"`
	AccountID       string  `json:"account_id"`
	SourceID        string  `json:"source_id,omitempty"`
	Running         bool    `json:"running"`
	LastState       string  `json:"last_state"`
	LastStartedAt   float64 `json:"last_started_at"`
	LastFinishedAt  float64 `json:"last_finished_at"`
	NextScheduledAt float64 `json:"next_scheduled_at"`
	NextAllowedAt   float64 `json:"next_allowed_at"`
	Reason          string  `json:"reason,omitempty"`
}

type PythonMonitorStatus struct {
	Version        int                         `json:"version"`
	Owner          string                      `json:"owner"`
	HeartbeatAt    float64                     `json:"heartbeat_at"`
	ConfigRevision string                      `json:"config_revision"`
	Sources        []PythonMonitorSourceStatus `json:"sources"`
}

type pythonControlRequest struct {
	Version        int     `json:"version"`
	OperationID    string  `json:"operation_id"`
	Owner          string  `json:"owner"`
	Action         string  `json:"action"`
	Platform       string  `json:"platform"`
	Stream         string  `json:"stream"`
	AccountID      string  `json:"account_id"`
	SourceID       string  `json:"source_id,omitempty"`
	ConfigRevision string  `json:"config_revision"`
	RouteRevision  string  `json:"route_revision"`
	IssuedAt       float64 `json:"issued_at"`
	ExpiresAt      float64 `json:"expires_at"`
}

type pythonControlResult struct {
	Version       int                     `json:"version"`
	OperationID   string                  `json:"operation_id"`
	Owner         string                  `json:"owner"`
	State         string                  `json:"state"`
	ErrorCode     string                  `json:"error_code,omitempty"`
	StartedAt     float64                 `json:"started_at,omitempty"`
	FinishedAt    float64                 `json:"finished_at,omitempty"`
	NextAllowedAt float64                 `json:"next_allowed_at,omitempty"`
	Handled       int                     `json:"handled,omitempty"`
	Scan          *mcpaction.ScanEvidence `json:"scan,omitempty"`
}

var pythonMonitorControls sync.Map
var errPythonControlFileReplaced = errors.New("Python monitor control file changed during open")

func NewPythonMonitorControl(cfg PythonMonitorControlConfig) (*PythonMonitorControl, error) {
	cfg.Directory = strings.TrimSpace(cfg.Directory)
	cfg.Owner = strings.TrimSpace(cfg.Owner)
	if cfg.RequestTTL == 0 {
		cfg.RequestTTL = 2 * time.Minute
	}
	if cfg.HeartbeatTTL == 0 {
		cfg.HeartbeatTTL = 90 * time.Second
	}
	if cfg.ResultWait == 0 {
		cfg.ResultWait = 10 * time.Second
	}
	c := &PythonMonitorControl{cfg: cfg, now: time.Now}
	if !cfg.Enabled {
		return c, nil
	}
	if !filepath.IsAbs(cfg.Directory) || !mcpaction.SafeID(cfg.Owner) || len(cfg.HMACKey) < 32 {
		return nil, errors.New("invalid Python monitor control configuration")
	}
	if cfg.RequestTTL < 5*time.Second || cfg.RequestTTL > 10*time.Minute ||
		cfg.HeartbeatTTL < 5*time.Second || cfg.HeartbeatTTL > 10*time.Minute ||
		cfg.ResultWait <= 0 || cfg.ResultWait > 2*time.Minute {
		return nil, errors.New("invalid Python monitor control timing")
	}
	if err := os.MkdirAll(cfg.Directory, 0o700); err != nil {
		return nil, err
	}
	if err := validatePythonControlDir(cfg.Directory); err != nil {
		return nil, err
	}
	for _, name := range []string{"requests", "claims", "results", "cancelled"} {
		if err := os.MkdirAll(filepath.Join(cfg.Directory, name), 0o700); err != nil {
			return nil, err
		}
		if err := validatePythonControlDir(filepath.Join(cfg.Directory, name)); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func validatePythonControlDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("Python monitor control path must be a real directory")
	}
	return nil
}

func readPythonControlFile(path string) ([]byte, error) {
	return readPythonControlFileOnce(path, os.Open)
}

func readPythonControlFileOnce(path string, open func(string) (*os.File, error)) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > pythonControlMaxFile {
		return nil, errors.New("invalid Python monitor control file")
	}
	f, err := open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) {
		return nil, errPythonControlFileReplaced
	}
	data, err := io.ReadAll(io.LimitReader(f, pythonControlMaxFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > pythonControlMaxFile {
		return nil, errors.New("Python monitor control file too large")
	}
	return data, nil
}

// The owner atomically replaces its signed heartbeat. On Windows in
// particular, a replacement between Lstat and Open can yield a different
// inode or a transient sharing error. Retry the complete checked read, not
// the stale handle or an unverified payload. Claims and results retain their
// existing read/validation behavior.
func readPythonHeartbeat(path string, open func(string) (*os.File, error)) ([]byte, error) {
	const attempts = 4
	for attempt := 0; ; attempt++ {
		data, err := readPythonControlFileOnce(path, open)
		var pathErr *os.PathError
		if err == nil || attempt == attempts-1 ||
			(!errors.Is(err, errPythonControlFileReplaced) && !errors.As(err, &pathErr)) {
			return data, err
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// SetMCPPythonControl is kept outside dashboard.go so startup wiring remains
// isolated. The control itself is local-only and has no subprocess capability.
func (d *Dashboard) SetMCPPythonControl(control *PythonMonitorControl) {
	if d == nil {
		return
	}
	if control == nil {
		pythonMonitorControls.Delete(d)
		return
	}
	pythonMonitorControls.Store(d, control)
}

func pythonMonitorControlFor(d *Dashboard) *PythonMonitorControl {
	if d == nil {
		return nil
	}
	v, ok := pythonMonitorControls.Load(d)
	if !ok {
		return nil
	}
	control, _ := v.(*PythonMonitorControl)
	return control
}

func (c *PythonMonitorControl) configured() bool {
	return c != nil && c.cfg.Enabled
}

func (c *PythonMonitorControl) encode(value any) ([]byte, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, []byte(c.cfg.HMACKey))
	_, _ = mac.Write(body)
	envelope := pythonControlEnvelope{
		Payload:   base64.RawURLEncoding.EncodeToString(body),
		Signature: hex.EncodeToString(mac.Sum(nil)),
	}
	return json.Marshal(envelope)
}

func (c *PythonMonitorControl) decode(data []byte, out any) error {
	var envelope pythonControlEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return err
	}
	body, err := base64.RawURLEncoding.DecodeString(envelope.Payload)
	if err != nil {
		return err
	}
	got, err := hex.DecodeString(envelope.Signature)
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, []byte(c.cfg.HMACKey))
	_, _ = mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return errors.New("invalid Python monitor HMAC")
	}
	return json.Unmarshal(body, out)
}

func (c *PythonMonitorControl) status() (PythonMonitorStatus, error) {
	var status PythonMonitorStatus
	if !c.configured() {
		return status, mcpaction.ErrUnavailable
	}
	data, err := readPythonHeartbeat(filepath.Join(c.cfg.Directory, "status.json"), os.Open)
	if err != nil {
		return status, mcpaction.ErrUnavailable
	}
	if err := c.decode(data, &status); err != nil || status.Version != 1 || status.Owner != c.cfg.Owner ||
		!mcpaction.SafeID(status.ConfigRevision) {
		return PythonMonitorStatus{}, mcpaction.ErrUnavailable
	}
	heartbeat := time.UnixMilli(int64(status.HeartbeatAt * 1000))
	now := c.now().UTC()
	if heartbeat.After(now.Add(30*time.Second)) || now.Sub(heartbeat) > c.cfg.HeartbeatTTL {
		return PythonMonitorStatus{}, mcpaction.ErrUnavailable
	}
	return status, nil
}

func (s *MCPReadService) PythonMonitorStatus(ctx context.Context) (PythonMonitorStatus, error) {
	if err := ctx.Err(); err != nil {
		return PythonMonitorStatus{}, err
	}
	control := pythonMonitorControlFor(s.d)
	if control == nil {
		return PythonMonitorStatus{}, mcpaction.ErrUnavailable
	}
	return control.status()
}

func (c *PythonMonitorControl) resolve(source Source, stream string) (PythonMonitorStatus, PythonMonitorSourceStatus, error) {
	status, err := c.status()
	if err != nil {
		return status, PythonMonitorSourceStatus{}, err
	}
	var matches []PythonMonitorSourceStatus
	for _, item := range status.Sources {
		if item.Platform != source.Platform || !strings.EqualFold(item.AccountID, source.AccountID) {
			continue
		}
		if item.SourceID != "" && source.ID != "" && item.SourceID != source.ID {
			continue
		}
		if stream != "" && item.Stream != stream {
			continue
		}
		matches = append(matches, item)
	}
	if len(matches) == 0 {
		return status, PythonMonitorSourceStatus{}, mcpaction.ErrUnsupported
	}
	if len(matches) != 1 {
		return status, PythonMonitorSourceStatus{}, mcpaction.ErrConflict
	}
	return status, matches[0], nil
}

func (c *PythonMonitorControl) ResolveSource(source Source) (PythonMonitorStatus, PythonMonitorSourceStatus, error) {
	return c.resolve(source, "")
}

func (c *PythonMonitorControl) ResolveStream(source Source, stream string) (PythonMonitorStatus, PythonMonitorSourceStatus, error) {
	if !mcpaction.SafeID(stream) {
		return PythonMonitorStatus{}, PythonMonitorSourceStatus{}, mcpaction.ErrInvalid
	}
	return c.resolve(source, stream)
}

func (c *PythonMonitorControl) Run(ctx context.Context, source Source, stream, routeRevision, operationID string) (mcpaction.Outcome, error) {
	status, item, err := c.ResolveStream(source, stream)
	if err != nil {
		return mcpaction.Outcome{}, err
	}
	if !mcpaction.SafeID(routeRevision) || !mcpaction.SafeID(operationID) {
		return mcpaction.Outcome{}, mcpaction.ErrInvalid
	}
	now := c.now().UTC()
	if item.Running {
		out := mcpaction.Outcome{Object: source.ID, State: "blocked", ErrorCode: "source_busy", Evidence: "python_monitor_status"}
		if item.NextAllowedAt > 0 {
			out.NextAllowedAt = time.UnixMilli(int64(item.NextAllowedAt * 1000)).UTC()
		}
		return out, nil
	}
	if item.NextAllowedAt > float64(now.Unix()) {
		return mcpaction.Outcome{
			Object: source.ID, State: "blocked", ErrorCode: "source_cooldown", Evidence: "python_monitor_status",
			NextAllowedAt: time.UnixMilli(int64(item.NextAllowedAt * 1000)).UTC(),
		}, nil
	}
	resultPath := filepath.Join(c.cfg.Directory, "results", operationID+".json")
	if out, ok := c.readResult(resultPath, operationID); ok {
		return out, nil
	}
	requestPath := filepath.Join(c.cfg.Directory, "requests", operationID+".json")
	claimPath := filepath.Join(c.cfg.Directory, "claims", operationID+".json")
	if _, err := os.Lstat(requestPath); errors.Is(err, os.ErrNotExist) {
		if _, claimErr := os.Lstat(claimPath); errors.Is(claimErr, os.ErrNotExist) {
			request := pythonControlRequest{
				Version: 1, OperationID: operationID, Owner: c.cfg.Owner, Action: "run",
				Platform: source.Platform, Stream: stream, AccountID: source.AccountID, SourceID: source.ID,
				ConfigRevision: status.ConfigRevision, RouteRevision: routeRevision,
				IssuedAt: float64(now.UnixMilli()) / 1000.0, ExpiresAt: float64(now.Add(c.cfg.RequestTTL).UnixMilli()) / 1000.0,
			}
			data, encodeErr := c.encode(request)
			if encodeErr != nil {
				return mcpaction.Outcome{}, mcpaction.ErrUnavailable
			}
			if err := atomicPythonControlWrite(requestPath, data); err != nil {
				return mcpaction.Outcome{}, mcpaction.ErrUnavailable
			}
		}
	}
	deadline := time.NewTimer(c.cfg.ResultWait)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if out, ok := c.readResult(resultPath, operationID); ok {
			return out, nil
		}
		select {
		case <-ctx.Done():
			return c.timeoutOutcome(requestPath, claimPath, operationID), nil
		case <-deadline.C:
			return c.timeoutOutcome(requestPath, claimPath, operationID), nil
		case <-ticker.C:
		}
	}
}

func atomicPythonControlWrite(path string, data []byte) error {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("refusing Python monitor symlink")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".mcp-control-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (c *PythonMonitorControl) readResult(path, operationID string) (mcpaction.Outcome, bool) {
	data, err := readPythonControlFile(path)
	if err != nil {
		return mcpaction.Outcome{}, false
	}
	var result pythonControlResult
	if c.decode(data, &result) != nil || result.Version != 1 || result.Owner != c.cfg.Owner ||
		result.OperationID != operationID || !mcpaction.SafeID(result.State) ||
		(result.ErrorCode != "" && !mcpaction.SafeID(result.ErrorCode)) || !result.Scan.Valid() {
		return mcpaction.Outcome{
			State: "uncertain", ErrorCode: "python_result_invalid", Evidence: "python_monitor_signed_result",
		}, true
	}
	out := mcpaction.Outcome{State: result.State, ErrorCode: result.ErrorCode, Evidence: "python_monitor_signed_result", Handled: result.Handled, Scan: result.Scan}
	if result.StartedAt > 0 {
		started := time.UnixMilli(int64(result.StartedAt * 1000)).UTC()
		out.BusinessStartedAt = &started
	}
	if result.NextAllowedAt > 0 {
		out.NextAllowedAt = time.UnixMilli(int64(result.NextAllowedAt * 1000)).UTC()
	}
	if result.FinishedAt > 0 {
		out.BusinessFinishedAt = time.UnixMilli(int64(result.FinishedAt * 1000)).UTC()
		out.BusinessUpdatedAt = out.BusinessFinishedAt
	}
	return out, true
}

func (c *PythonMonitorControl) timeoutOutcome(requestPath, claimPath, operationID string) mcpaction.Outcome {
	cancelledPath := filepath.Join(c.cfg.Directory, "cancelled", operationID+".json")
	if err := os.Rename(requestPath, cancelledPath); err == nil {
		return mcpaction.Outcome{
			State: "blocked", ErrorCode: "python_owner_no_claim",
			Evidence: "python_monitor_request_cancelled",
		}
	}
	if _, err := os.Lstat(claimPath); err == nil {
		return mcpaction.Outcome{
			State: "uncertain", ErrorCode: "python_claimed_outcome_unknown",
			Evidence: "python_monitor_claim_without_result",
		}
	}
	return mcpaction.Outcome{
		State: "uncertain", ErrorCode: "python_claim_state_unknown",
		Evidence: "python_monitor_request_state_unknown",
	}
}

// ValidatePythonForward binds a Python manual operation to the exact business
// route produced by the normal planner at /forward acceptance time.
func (s *MCPReadService) ValidatePythonForward(ctx context.Context, operationID string, planned tasks.Task) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.d == nil || !mcpaction.SafeID(operationID) {
		return mcpaction.ErrInvalid
	}
	control := pythonMonitorControlFor(s.d)
	if control == nil || !control.configured() {
		return mcpaction.ErrUnavailable
	}
	if _, err := os.Lstat(filepath.Join(control.cfg.Directory, "results", operationID+".json")); err == nil {
		return mcpaction.ErrConflict
	} else if !errors.Is(err, os.ErrNotExist) {
		return mcpaction.ErrUnavailable
	}
	claimPath := filepath.Join(control.cfg.Directory, "claims", operationID+".json")
	data, err := readPythonControlFile(claimPath)
	if err != nil {
		return mcpaction.ErrUnavailable
	}
	var claim pythonControlRequest
	if control.decode(data, &claim) != nil || claim.Version != 1 || claim.OperationID != operationID ||
		claim.Owner != control.cfg.Owner || claim.Action != "run" ||
		!mcpaction.SafeID(claim.Platform) || !mcpaction.SafeID(claim.Stream) ||
		!mcpaction.SafeID(claim.AccountID) || !mcpaction.SafeID(claim.SourceID) ||
		!mcpaction.SafeID(claim.ConfigRevision) || !mcpaction.SafeID(claim.RouteRevision) {
		return mcpaction.ErrForbidden
	}
	now := control.now().UTC()
	issued := time.UnixMilli(int64(claim.IssuedAt * 1000))
	expires := time.UnixMilli(int64(claim.ExpiresAt * 1000))
	if expires.Before(now) || issued.After(now.Add(30*time.Second)) || !expires.After(issued) ||
		expires.Sub(issued) > control.cfg.RequestTTL {
		return mcpaction.ErrForbidden
	}
	status, err := control.status()
	if err != nil || status.ConfigRevision != claim.ConfigRevision {
		return mcpaction.ErrUnavailable
	}
	var source Source
	found := 0
	if s.d.sourceRegistry == nil {
		return mcpaction.ErrUnavailable
	}
	for _, candidate := range s.d.sourceRegistry.ListAll(true) {
		if candidate.ID == claim.SourceID {
			source = candidate
			found++
		}
	}
	if found != 1 || !source.Enabled || source.State != SourceStateApplied ||
		source.Platform != claim.Platform || !strings.EqualFold(source.AccountID, claim.AccountID) {
		return mcpaction.ErrForbidden
	}
	native := s.d.sourceRuntimeControl(source)
	if native.NativeConfigured {
		return mcpaction.ErrConflict
	}
	if _, _, err := control.ResolveStream(source, claim.Stream); err != nil {
		// A heartbeat can lag the in-memory Running bit, so source/stream
		// presence is authoritative while the signed claim is active.
		return mcpaction.ErrForbidden
	}
	routing := planned.RoutingSource()
	if routing.Site != claim.Platform || !strings.EqualFold(routing.Account, claim.AccountID) {
		return mcpaction.ErrForbidden
	}
	if planned.URL != "" {
		media, err := site.ParseMCPMedia(planned.URL)
		// RoutingSource normalizes IDs for route matching; keep the original
		// case-sensitive content ID when checking the actual media identity.
		if err != nil || media.Platform != claim.Platform || media.ContentID != planned.Source.ContentID {
			return mcpaction.ErrForbidden
		}
		// A Story claim cannot authorize Feed/Reels or the reverse, even
		// for the same account and frozen destination.
		allowed := (claim.Platform == "x" && claim.Stream == "timeline" && media.Kind == "post") ||
			(claim.Platform == "instagram" && claim.Stream == "stories" && media.Kind == "story") ||
			(claim.Platform == "instagram" && claim.Stream == "feed_reels" && (media.Kind == "p" || media.Kind == "reel")) ||
			(claim.Platform == "youtube" && claim.Stream == "live" && media.Kind == "video")
		if !allowed {
			return mcpaction.ErrForbidden
		}
	}
	routeRevision, _, err := s.collectorDeliveryRevision(planned)
	if err != nil || routeRevision != claim.RouteRevision {
		return mcpaction.ErrConflict
	}
	return nil
}

// ValidatePythonForwardSignature authenticates the exact /forward body before
// the API reconstructs and route-plans it. The route itself is validated
// separately by ValidatePythonForward after planning.
func (s *MCPReadService) ValidatePythonForwardSignature(ctx context.Context, operationID string, body []byte, signature string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.d == nil || !mcpaction.SafeID(operationID) ||
		len(body) == 0 || len(body) > pythonControlMaxFile || len(signature) != sha256.Size*2 {
		return mcpaction.ErrInvalid
	}
	control := pythonMonitorControlFor(s.d)
	if control == nil || !control.configured() {
		return mcpaction.ErrUnavailable
	}
	got, err := hex.DecodeString(signature)
	if err != nil {
		return mcpaction.ErrForbidden
	}
	mac := hmac.New(sha256.New, []byte(control.cfg.HMACKey))
	_, _ = mac.Write([]byte(operationID))
	_, _ = mac.Write([]byte("\n"))
	_, _ = mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return mcpaction.ErrForbidden
	}
	return nil
}
