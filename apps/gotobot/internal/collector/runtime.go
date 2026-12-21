package collectors

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"gotobot/internal/delivery/notifyfmt"
	"log"
	"strings"
	"sync"
	"time"

	"gotobot/internal/scheduler/tasks"
)

type RuntimeSchedule struct {
	Collector Collector
	Interval  time.Duration
	Jitter    time.Duration
	// Paused prevents automatic and ordinary manual polling. The collector
	// remains addressable for an explicit historical replay.
	Paused bool
}

// Runtime gives each source its own polling clock. A slow or rate-limited
// platform therefore does not hold a global forwarding lock or delay other
// platforms.
type Runtime struct {
	store           *StateStore
	policy          RetryPolicy
	now             func() time.Time
	schedules       []RuntimeSchedule
	handler         PostHandler
	cleanups        []func()
	locksMu         sync.Mutex
	locks           map[string]*sync.Mutex
	gateMu          sync.RWMutex
	pollGate        func(string) error
	linkAlert       func(context.Context, string, string) error
	eventDispatcher func(context.Context, string, string) error
	personResolver  func(platform, accountID string) string
}

// SetLINKAlert connects the existing admin notifications before Run starts.
func (r *Runtime) SetLINKAlert(dispatch func(context.Context, string, string) error) {
	r.linkAlert = dispatch
}

// SetEventDispatcher routes one notice for each actual collector poll.
func (r *Runtime) SetEventDispatcher(dispatch func(context.Context, string, string) error) {
	if r != nil {
		r.eventDispatcher = dispatch
	}
}

func (r *Runtime) SetPersonResolver(resolve func(platform, accountID string) string) {
	if r == nil {
		return
	}
	r.personResolver = resolve
	if handler, ok := r.handler.(interface {
		SetPersonResolver(func(platform, accountID string) string)
	}); ok {
		handler.SetPersonResolver(resolve)
	}
}

type replayPreparer interface {
	PrepareReplay(context.Context, CollectedPost) (CollectedPost, []string, error)
}

type replayMediaPreparer interface {
	PrepareReplayMedia(context.Context, CollectedPost) (CollectedPost, []string, error)
}

// HistoricalCollector is implemented by collectors that can obtain their
// complete source history without advancing their live polling cursor.
type HistoricalCollector interface {
	FetchHistory(context.Context) (FetchResult, error)
}

type HistoricalSinceCollector interface {
	FetchHistorySince(context.Context, time.Time) (FetchResult, error)
}

func NewRuntime(store *StateStore, policy RetryPolicy, now func() time.Time, schedules ...RuntimeSchedule) *Runtime {
	if now == nil {
		now = time.Now
	}
	return &Runtime{store: store, policy: policy, now: now, schedules: append([]RuntimeSchedule(nil), schedules...), locks: make(map[string]*sync.Mutex)}
}

// SetPollingGate attaches a read-only control-plane gate. It is evaluated for
// every automatic or ordinary manual poll after acquiring the source lock.
// It does not cancel a poll that was already admitted, or affect explicit replay.
func (r *Runtime) SetPollingGate(gate func(string) error) {
	if r == nil {
		return
	}
	r.gateMu.Lock()
	r.pollGate = gate
	r.gateMu.Unlock()
}

// AttachLINKRoomPollingGate wires a per-room gate into existing shared-login
// LINK collectors without adding a second login, schedule or database.
// Call only at startup before Run; ordinary polls consult the Registry live.
func (r *Runtime) AttachLINKRoomPollingGate(gate func(string, string) error) int {
	if r == nil {
		return 0
	}
	attached := 0
	for _, schedule := range r.schedules {
		if source, ok := schedule.Collector.(interface {
			SetRoomPollingGate(func(string, string) error)
		}); ok {
			source.SetRoomPollingGate(gate)
			attached++
		}
	}
	return attached
}

// LINKRoomPollingConfig returns true only for EXACTLY one real, gate-attached
// LINK collector that was configured to include the public room.
func (r *Runtime) LINKRoomPollingConfig(platform, roomID string) (configured, paused bool) {
	if r == nil {
		return false, false
	}
	matched := 0
	for _, schedule := range r.schedules {
		if source, ok := schedule.Collector.(interface {
			RoomPollingConfigured(string, string) bool
		}); ok && source.RoomPollingConfigured(platform, roomID) {
			matched++
			paused = schedule.Paused
		}
	}
	return matched == 1, paused
}

// PollingConfig describes the immutable startup boundary. A registry switch
// cannot create a collector or promote a replay-only source to regular polling.
func (r *Runtime) PollingConfig(sourceKey string) (configured, paused bool) {
	if r == nil {
		return false, false
	}
	for _, schedule := range r.schedules {
		if schedule.Collector != nil && schedule.Collector.SourceKey() == sourceKey {
			return true, schedule.Paused
		}
	}
	return false, false
}

func (r *Runtime) pollingAllowed(sourceKey string) error {
	configured, paused := r.PollingConfig(sourceKey)
	if !configured {
		return errors.New("collector source is not configured")
	}
	if paused {
		return errors.New("collector source polling is paused by startup configuration")
	}
	r.gateMu.RLock()
	gate := r.pollGate
	r.gateMu.RUnlock()
	if gate != nil {
		return gate(sourceKey)
	}
	return nil
}

func (r *Runtime) SetHandler(handler PostHandler) {
	if r != nil {
		r.handler = handler
	}
}

// SetReplayCacheObserver attaches the cache-to-delivery bridge after the
// coordinator is constructed. It is configured during startup before polling
// begins and leaves other handler implementations unchanged.
func (r *Runtime) SetReplayCacheObserver(observer ReplayCacheObserver) bool {
	if r == nil {
		return false
	}
	handler, ok := r.handler.(*ArchivePostHandler)
	if !ok {
		return false
	}
	handler.SetReplayCacheObserver(observer)
	return true
}

func (r *Runtime) AddSchedule(schedule RuntimeSchedule) {
	if r != nil && schedule.Collector != nil {
		r.schedules = append(r.schedules, schedule)
	}
}

func (r *Runtime) AddCleanup(cleanup func()) {
	if r != nil && cleanup != nil {
		r.cleanups = append(r.cleanups, cleanup)
	}
}

func (r *Runtime) Close() {
	if r == nil {
		return
	}
	for index := len(r.cleanups) - 1; index >= 0; index-- {
		r.cleanups[index]()
	}
	r.cleanups = nil
}

func (r *Runtime) StateStore() *StateStore {
	if r == nil {
		return nil
	}
	return r.store
}

// SourceKeys returns the configured source identities for safe control-plane
// selection. It never returns credentials or collector internals.
func (r *Runtime) SourceKeys() []string {
	if r == nil {
		return nil
	}
	keys := make([]string, 0, len(r.schedules))
	for _, schedule := range r.schedules {
		if schedule.Collector == nil {
			continue
		}
		key := schedule.Collector.SourceKey()
		if key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

// PausedSourceKeys returns configured collectors whose regular polling is
// intentionally paused. It exposes only safe source identifiers.
func (r *Runtime) PausedSourceKeys() []string {
	if r == nil {
		return nil
	}
	keys := make([]string, 0, len(r.schedules))
	for _, schedule := range r.schedules {
		if schedule.Collector == nil {
			continue
		}
		if key := schedule.Collector.SourceKey(); key != "" && r.pollingAllowed(key) != nil {
			keys = append(keys, key)
		}
	}
	return keys
}

func (r *Runtime) Run(ctx context.Context) error {
	if r == nil || r.store == nil || r.handler == nil {
		return errors.New("collector runtime is not configured")
	}
	if ctx == nil {
		return errors.New("collector runtime context is nil")
	}
	done := make(chan struct{})
	var waitGroup sync.WaitGroup
	for _, schedule := range r.schedules {
		schedule := schedule
		if schedule.Collector == nil || schedule.Paused {
			continue
		}
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			r.runSchedule(ctx, schedule)
		}()
	}
	go func() {
		waitGroup.Wait()
		close(done)
	}()
	select {
	case <-ctx.Done():
		<-done
		return nil
	case <-done:
		return nil
	}
}

func (r *Runtime) RunOne(ctx context.Context, collector Collector) RunReport {
	if r == nil {
		return RunReport{Error: errors.New("collector runtime is nil")}
	}
	return r.runOneWithHandler(ctx, collector, r.handler, false, true)
}

func (r *Runtime) runOneWithHandler(ctx context.Context, collector Collector, handler PostHandler, guarded, skipOverlap bool) RunReport {
	if r == nil {
		return RunReport{Error: errors.New("collector runtime is nil")}
	}
	if collector == nil {
		return RunReport{Error: errors.New("collector is nil")}
	}
	sourceKey := collector.SourceKey()
	lock := r.lockFor(sourceKey)
	if skipOverlap {
		if !lock.TryLock() {
			platform, _, _ := strings.Cut(sourceKey, ":")
			log.Printf("collector event=overlap_skipped platform=%q", platform)
			return RunReport{SourceKey: sourceKey, Skipped: true}
		}
	} else {
		lock.Lock()
	}
	defer lock.Unlock()
	if err := r.pollingAllowed(sourceKey); err != nil {
		return RunReport{SourceKey: sourceKey, Skipped: true, Error: err}
	}
	runner := NewRunner(r.store, r.policy, r.now, collector)
	runner.SetHandler(handler)
	if !guarded {
		runner.EventDispatcher = r.eventDispatcher
	}
	runner.ResolvePerson = r.personResolver
	report := runner.RunOnce(ctx)[0]
	if r.store != nil && ctx.Err() == nil && report.Error != nil && !guarded && isLINKSource(report.SourceKey) {
		state, found, err := r.store.Load(report.SourceKey)
		if err == nil && found && state.ConsecutiveFail == 2 {
			r.alertLINKFailure(ctx, report)
		}
	}
	return report
}

type guardedTaskPlanner struct {
	inner    tasks.Planner
	validate func(tasks.Task) error
}

func (p guardedTaskPlanner) Plan(task tasks.Task) (tasks.Task, error) {
	if p.inner == nil || p.validate == nil {
		return tasks.Task{}, errors.New("collector route guard is not configured")
	}
	planned, err := p.inner.Plan(task)
	if err != nil {
		return tasks.Task{}, err
	}
	planned.MCPScoped = true
	if err := p.validate(planned); err != nil {
		return tasks.Task{}, err
	}
	return planned, nil
}

// SupportsGuardedRun reports whether the configured production handler can
// validate the actual route snapshot immediately before each task is submitted.
// The guard clones only the handler/submission wrappers; archive, downloader and
// durable sink ownership remain the same as normal polling.
func (r *Runtime) SupportsGuardedRun() bool {
	if r == nil {
		return false
	}
	handler, ok := r.handler.(*ArchivePostHandler)
	if !ok || handler == nil {
		return false
	}
	submitter, ok := handler.submitter.(*PostSubmitter)
	return ok && submitter != nil && submitter.planner != nil && submitter.sink != nil
}

func (r *Runtime) guardedHandler(sourceKey string, validate func(tasks.Task) error) (PostHandler, error) {
	if !r.SupportsGuardedRun() || validate == nil {
		return nil, errors.New("collector route guard is unavailable")
	}
	handler := r.handler.(*ArchivePostHandler)
	submitter := handler.submitter.(*PostSubmitter)
	submitterCopy := *submitter
	submitterCopy.planner = guardedTaskPlanner{inner: submitter.planner, validate: validate}
	handlerCopy := *handler
	handlerCopy.submitter = &submitterCopy
	handlerCopy.liveNotifier = nil
	if handlerCopy.replayObserver != nil {
		handlerCopy.replayObserver = guardedReplayObserver{handlerCopy.replayObserver}
	}
	return guardedPostHandler{inner: &handlerCopy, sourceKey: sourceKey}, nil
}

// RunOneBySource performs one serialized manual scan of a configured source.
// Scheduled scans use the same per-source lock, so a manual scan cannot race
// the regular poller or duplicate its cursor transition.
func (r *Runtime) RunOneBySource(ctx context.Context, sourceKey string) RunReport {
	if r == nil {
		return RunReport{Error: errors.New("collector runtime is nil")}
	}
	for _, schedule := range r.schedules {
		if schedule.Collector != nil && schedule.Collector.SourceKey() == sourceKey {
			if schedule.Paused {
				return RunReport{SourceKey: sourceKey, Error: errors.New("collector source polling is paused")}
			}
			return r.runOneWithHandler(ctx, schedule.Collector, r.handler, false, false)
		}
	}
	return RunReport{SourceKey: sourceKey, Error: errors.New("collector source is not configured")}
}

// RunOneBySourceGuarded performs the same serialized, gated manual scan as
// RunOneBySource, but validates the concrete task route produced by the real
// planner immediately before durable submission. It is used by approved control
// plane actions so a route edit cannot redirect work after preview.
func (r *Runtime) RunOneBySourceGuarded(ctx context.Context, sourceKey string, validate func(tasks.Task) error) RunReport {
	if r == nil {
		return RunReport{Error: errors.New("collector runtime is nil")}
	}
	handler, err := r.guardedHandler(sourceKey, validate)
	if err != nil {
		return RunReport{SourceKey: sourceKey, Skipped: true, Error: err}
	}
	for _, schedule := range r.schedules {
		if schedule.Collector != nil && schedule.Collector.SourceKey() == sourceKey {
			if schedule.Paused {
				return RunReport{SourceKey: sourceKey, Skipped: true, Error: errors.New("collector source polling is paused")}
			}
			return r.runOneWithHandler(ctx, schedule.Collector, handler, true, false)
		}
	}
	return RunReport{SourceKey: sourceKey, Skipped: true, Error: errors.New("collector source is not configured")}
}

// Explicit LINK history can use replay-only schedules. Social history
// performs live discovery and must prove ownership after taking the lock.
func (r *Runtime) checkHistoryOwner(key string) error {
	platform, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(key)), ":")
	switch platform {
	case "instagram", "x", "youtube", "showroom":
		return r.pollingAllowed(key)
	}
	return nil
}

// ReplayBySource holds the same source lock as scheduled polling for the
// whole replay. New live messages therefore remain unscanned until history
// has reached its terminal state and cannot overtake older messages in the
// target channel.
func (r *Runtime) ReplayBySource(ctx context.Context, sourceKey string, handle func(context.Context, CollectedPost) error) error {
	if r == nil || r.handler == nil {
		return errors.New("collector runtime is not configured")
	}
	if handle == nil {
		return errors.New("replay handler is required")
	}
	var collector Collector
	for _, schedule := range r.schedules {
		if schedule.Collector != nil && schedule.Collector.SourceKey() == sourceKey {
			collector = schedule.Collector
			break
		}
	}
	if collector == nil {
		return errors.New("collector source is not configured")
	}
	lock := r.lockFor(sourceKey)
	lock.Lock()
	defer lock.Unlock()
	if err := r.checkHistoryOwner(sourceKey); err != nil {
		return err
	}
	var result FetchResult
	var err error
	if historical, ok := collector.(HistoricalCollector); ok {
		result, err = historical.FetchHistory(ctx)
	} else {
		result, err = collector.Fetch(ctx, CollectorState{SourceKey: sourceKey})
	}
	if err != nil {
		return err
	}
	for _, post := range result.Posts {
		if err := handle(ctx, post); err != nil {
			return err
		}
	}
	return nil
}

// ReplayByRoom reads complete history without changing live cursors and passes
// only posts from the requested LINK room to the callback.
func (r *Runtime) ReplayByRoom(ctx context.Context, platform, roomID string, handle func(context.Context, CollectedPost) error) error {
	return r.ReplayByRoomSince(ctx, platform, roomID, time.Time{}, handle)
}

// ReplayByRoomSince uses a source-native cutoff scan when available and keeps
// the normal polling cursor unchanged.
func (r *Runtime) ReplayByRoomSince(ctx context.Context, platform, roomID string, cutoff time.Time, handle func(context.Context, CollectedPost) error) error {
	if r == nil || handle == nil {
		return errors.New("collector runtime or replay handler is not configured")
	}
	platform = strings.ToLower(strings.TrimSpace(platform))
	roomID = strings.TrimSpace(roomID)
	if platform == "" || roomID == "" {
		return errors.New("replay platform and room are required")
	}
	found := false
	for _, schedule := range r.schedules {
		collector := schedule.Collector
		if collector == nil || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(collector.SourceKey())), platform+":") {
			continue
		}
		historical, ok := collector.(HistoricalCollector)
		historicalSince, hasCutoffScan := collector.(HistoricalSinceCollector)
		if !ok && !(hasCutoffScan && !cutoff.IsZero()) {
			continue
		}
		found = true
		lock := r.lockFor(collector.SourceKey())
		lock.Lock()
		if err := r.checkHistoryOwner(collector.SourceKey()); err != nil {
			lock.Unlock()
			return err
		}
		var result FetchResult
		var err error
		if !cutoff.IsZero() && hasCutoffScan {
			result, err = historicalSince.FetchHistorySince(ctx, cutoff)
		} else {
			result, err = historical.FetchHistory(ctx)
		}
		if err == nil {
			for _, post := range result.Posts {
				identity := post.Source.Normalized()
				if identity.Platform != platform || identity.Account != roomID {
					continue
				}
				if err = handle(ctx, post); err != nil {
					break
				}
			}
		}
		lock.Unlock()
		if err != nil {
			return err
		}
	}
	if !found {
		return errors.New("historical source collector unavailable")
	}
	return nil
}

// RefreshReplayTimestamps performs a read-only historical source request and
// passes only one configured room to the replay-cache updater. It shares the
// source lock with polling and replay, and never advances the live cursor.
func (r *Runtime) RefreshReplayTimestamps(ctx context.Context, sourceKey, roomID string, update func([]CollectedPost) (int, int, error)) (int, int, error) {
	if r == nil {
		return 0, 0, errors.New("collector runtime is not configured")
	}
	if ctx == nil {
		return 0, 0, errors.New("collector runtime context is nil")
	}
	if update == nil {
		return 0, 0, errors.New("replay timestamp updater is required")
	}
	sourceKey = strings.ToLower(strings.TrimSpace(sourceKey))
	roomID = strings.TrimPrefix(strings.TrimSpace(roomID), "@")
	if sourceKey == "" || roomID == "" {
		return 0, 0, errors.New("replay source key and room are required")
	}
	var collector Collector
	for _, schedule := range r.schedules {
		if schedule.Collector != nil && strings.EqualFold(strings.TrimSpace(schedule.Collector.SourceKey()), sourceKey) {
			collector = schedule.Collector
			break
		}
	}
	if collector == nil {
		return 0, 0, errors.New("collector source is not configured")
	}
	historical, ok := collector.(HistoricalCollector)
	if !ok {
		return 0, 0, errors.New("collector source history is unavailable")
	}
	lock := r.lockFor(collector.SourceKey())
	lock.Lock()
	defer lock.Unlock()
	if err := r.checkHistoryOwner(collector.SourceKey()); err != nil {
		return 0, 0, err
	}
	result, err := historical.FetchHistory(ctx)
	if err != nil {
		return 0, 0, err
	}
	platform := replaySourcePlatform(sourceKey)
	room := normalizeIdentityPart(roomID)
	selected := make([]CollectedPost, 0)
	for _, post := range result.Posts {
		identity := post.Source.Normalized()
		if identity.Platform == platform && identity.Account == room {
			selected = append(selected, post)
		}
	}
	if len(selected) == 0 {
		// Preserve the requested scope so the cache updater can count any
		// undated cached entries even when the source returns no room posts.
		selected = append(selected, CollectedPost{Source: SourceIdentity{Platform: platform, Account: room}})
	}
	return update(selected)
}

// PrepareReplayPost delegates media preparation to the configured archive
// handler without exposing credentials or filesystem paths to the dashboard.
func (r *Runtime) PrepareReplayPost(ctx context.Context, post CollectedPost) (CollectedPost, []string, error) {
	if r == nil {
		return CollectedPost{}, nil, errors.New("collector runtime is not configured")
	}
	preparer, ok := r.handler.(replayPreparer)
	if !ok {
		return CollectedPost{}, nil, errors.New("collector replay preparation is unavailable")
	}
	return preparer.PrepareReplay(ctx, post)
}

// PrepareReplayMedia retains original source text and only downloads/validates
// media for a separately scoped delivery target.
func (r *Runtime) PrepareReplayMedia(ctx context.Context, post CollectedPost) (CollectedPost, []string, error) {
	if r == nil {
		return CollectedPost{}, nil, errors.New("collector runtime is not configured")
	}
	preparer, ok := r.handler.(replayMediaPreparer)
	if !ok {
		return CollectedPost{}, nil, errors.New("replay media preparation is unavailable")
	}
	return preparer.PrepareReplayMedia(ctx, post)
}

func (r *Runtime) lockFor(sourceKey string) *sync.Mutex {
	r.locksMu.Lock()
	defer r.locksMu.Unlock()
	if r.locks == nil {
		r.locks = make(map[string]*sync.Mutex)
	}
	if lock := r.locks[sourceKey]; lock != nil {
		return lock
	}
	lock := &sync.Mutex{}
	r.locks[sourceKey] = lock
	return lock
}

func (r *Runtime) runSchedule(ctx context.Context, schedule RuntimeSchedule) {
	for ctx.Err() == nil {
		report := r.RunOne(ctx, schedule.Collector)
		interval := schedule.Interval
		if interval <= 0 {
			interval = 5 * time.Minute
		}
		if schedule.Jitter > 0 {
			interval += randomDuration(schedule.Jitter)
		}
		timer := time.NewTimer(r.linkFailureInterval(ctx, report, interval))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (r *Runtime) linkFailureInterval(ctx context.Context, report RunReport, interval time.Duration) time.Duration {
	if ctx.Err() != nil || !isLINKSource(report.SourceKey) {
		return interval
	}
	state, found, err := r.store.Load(report.SourceKey)
	if err != nil || !found || state.ConsecutiveFail == 0 {
		return interval
	}
	return max(interval, collectorNextAllowedAt(state).Sub(r.now()))
}

func isLINKSource(sourceKey string) bool {
	return strings.HasPrefix(sourceKey, "melink:") || strings.HasPrefix(sourceKey, "joylink:")
}

func (r *Runtime) alertLINKFailure(ctx context.Context, report RunReport) {
	message := fmt.Sprintf("LINK 复查仍失败：%s（%s）；已按 35 分钟间隔等待下一次检查。", report.SourceKey, shortCollectorError(report.Error))
	if r.linkAlert == nil {
		log.Print(message)
		return
	}
	alertCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := r.linkAlert(notifyfmt.WithAlertIdentity(alertCtx, report.SourceKey, failureCode(report.Error)), "collector.link.failed", message); err != nil {
		log.Printf("%s 管理告警未送达", message)
	}
}

func randomDuration(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return 0
	}
	return time.Duration(binary.LittleEndian.Uint64(raw[:]) % uint64(max+1))
}

type guardedReplayObserver struct{ ReplayCacheObserver }

func (guardedReplayObserver) DeliverCachedReplay(context.Context, CollectedPost) (bool, error) {
	return false, errors.New("active historical replay is not authorized by manual collector action")
}

type guardedPostHandler struct {
	inner     *ArchivePostHandler
	sourceKey string
}

func (g guardedPostHandler) Handle(ctx context.Context, p CollectedPost, baseline bool) error {
	n := p.Source.Normalized()
	if !strings.EqualFold(n.Platform+":"+n.Account, g.sourceKey) {
		return errors.New("collector emitted another source")
	}
	return g.inner.Handle(ctx, p, baseline)
}
func (g guardedPostHandler) AlreadySeen(p CollectedPost) bool { return g.inner.AlreadySeen(p) }
