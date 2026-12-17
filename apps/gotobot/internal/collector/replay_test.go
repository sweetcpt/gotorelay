package collectors

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

type replayTestHistory struct{ posts []CollectedPost }

func (h replayTestHistory) Count(string, string) (int, error) { return len(h.posts), nil }
func (h replayTestHistory) List(string, string) ([]ReplayCachedPost, error) {
	return replayCachedPosts(h.posts), nil
}

type replayBlockingHistory struct {
	posts   []CollectedPost
	started chan<- struct{}
	release <-chan struct{}
}

func (h replayBlockingHistory) Count(string, string) (int, error) { return len(h.posts), nil }
func (h replayBlockingHistory) List(string, string) ([]ReplayCachedPost, error) {
	select {
	case h.started <- struct{}{}:
	default:
	}
	<-h.release
	return replayCachedPosts(h.posts), nil
}

func replayCachedPosts(posts []CollectedPost) []ReplayCachedPost {
	entries := make([]ReplayCachedPost, 0, len(posts))
	for _, post := range posts {
		entries = append(entries, ReplayCachedPost{Post: post})
	}
	return entries
}

type replayTestDeliverer struct {
	mu        sync.Mutex
	calls     []string
	failFirst bool
}

func (d *replayTestDeliverer) DeliverReplay(_ context.Context, _ tasks.Target, text, _ string, _ []string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, text)
	if d.failFirst {
		d.failFirst = false
		return errors.New("temporary telegram failure")
	}
	return nil
}

func (d *replayTestDeliverer) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.calls)
}

func (d *replayTestDeliverer) snapshot() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.calls...)
}

type replayGateDeliverer struct {
	mu      sync.Mutex
	calls   []string
	started chan<- struct{}
	release <-chan struct{}
	blocked bool
}

func (d *replayGateDeliverer) DeliverReplay(_ context.Context, _ tasks.Target, text, _ string, _ []string) error {
	d.mu.Lock()
	d.calls = append(d.calls, text)
	block := !d.blocked
	d.blocked = true
	d.mu.Unlock()
	if block {
		select {
		case d.started <- struct{}{}:
		default:
		}
		<-d.release
	}
	return nil
}

func (d *replayGateDeliverer) snapshot() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.calls...)
}

func TestReplayTextUsesRoomNameAndOriginalJST(t *testing.T) {
	post := CollectedPost{
		Author:       "different author",
		Text:         "明日から仕事や学校が始まる方も多いのかな？",
		PublishedAt:  time.Date(2026, 8, 10, 10, 18, 2, 0, time.UTC),
		DiscoveredAt: time.Date(2026, 8, 16, 10, 18, 2, 0, time.UTC),
		Metadata:     map[string]string{"room_name": "示例 成员10"},
	}
	if got, want := replayText(post), "#示例成员10\n2026-08-10 19:18:02 JST\n明日から仕事や学校が始まる方も多いのかな？"; got != want {
		t.Fatalf("replay text = %q, want %q", got, want)
	}
	if got, want := replayMediaCaption(post), "#示例成员10\n2026-08-10 19:18:02 JST"; got != want {
		t.Fatalf("replay media caption = %q, want %q", got, want)
	}
}

func TestReplayOwnershipIncludesMEAndJOY(t *testing.T) {
	coordinator := &ReplayCoordinator{}
	for _, platform := range []string{"melink", "joylink"} {
		if !coordinator.OwnsCachedReplay(CollectedPost{Source: SourceIdentity{Platform: platform}}) {
			t.Fatalf("%s is not owned by the shared replay route", platform)
		}
	}
	if coordinator.OwnsCachedReplay(CollectedPost{Source: SourceIdentity{Platform: "x"}}) {
		t.Fatal("unrelated source was claimed by the replay route")
	}
}

func TestReplayRejectsMissingOriginalTimestampInsteadOfUsingDiscoveryTime(t *testing.T) {
	post := CollectedPost{
		Source:       SourceIdentity{Platform: "melink", Account: "43", ContentID: "undated"},
		Text:         "原文",
		DiscoveredAt: time.Date(2026, 8, 16, 10, 18, 2, 0, time.UTC),
	}
	deliverer := &replayTestDeliverer{}
	coordinator, err := NewReplayCoordinator(ReplayConfig{
		Path:      filepath.Join(t.TempDir(), "collector-replay.json"),
		History:   replayTestHistory{posts: []CollectedPost{post}},
		Deliverer: deliverer,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.Start(context.Background(), "first", tasks.Target{Kind: tasks.PeerChannel, ID: 123}, "melink:talk-vault", "43", false, false); err != nil {
		t.Fatal(err)
	}
	record := waitReplay(t, coordinator, "first", ReplayFailed)
	if got, want := record.LastError, "missing_published_timestamp"; got != want {
		t.Fatalf("missing timestamp error = %q, want %q", got, want)
	}
	if got := deliverer.count(); got != 0 {
		t.Fatalf("undated post was delivered using discovery time: %d calls", got)
	}
}

func TestReplaySkipsCompletedUndatedMessageBeforeTimestampValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "collector-replay.json")
	post := CollectedPost{
		Source:       SourceIdentity{Platform: "melink", Account: "43", ContentID: "already-sent"},
		Text:         "already sent",
		DiscoveredAt: time.Date(2026, 8, 16, 10, 18, 2, 0, time.UTC),
	}
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 123}
	id := replayID("first", "melink:talk-vault", "43")
	ledger := map[string]ReplayRecord{id: {
		ID: id, TargetID: "first", Target: target, SourceKey: "melink:talk-vault", RoomID: "43",
		Status: ReplayFailed, TotalSeen: 1, Completed: 1,
		Messages: map[string]ReplayMessage{post.ExternalKey(): {Status: ReplayMessageCompleted}},
	}}
	data, err := json.Marshal(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	deliverer := &replayTestDeliverer{}
	coordinator, err := NewReplayCoordinator(ReplayConfig{
		Path: path, History: replayTestHistory{posts: []CollectedPost{post}}, Deliverer: deliverer,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.Start(context.Background(), "first", target, "melink:talk-vault", "43", false, false); err != nil {
		t.Fatal(err)
	}
	record := waitReplay(t, coordinator, "first", ReplayCompleted)
	if got := deliverer.count(); got != 0 {
		t.Fatalf("completed undated post was delivered: %d calls", got)
	}
	if got, want := record.Completed, 1; got != want {
		t.Fatalf("completed count = %d, want %d", got, want)
	}
}

func TestReplayStartRejectsEmptyCacheWithoutReadingSource(t *testing.T) {
	coordinator, err := NewReplayCoordinator(ReplayConfig{Path: filepath.Join(t.TempDir(), "collector-replay.json"), History: replayTestHistory{}, Deliverer: &replayTestDeliverer{}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = coordinator.Start(context.Background(), "first", tasks.Target{Kind: tasks.PeerChannel, ID: 123}, "melink:talk-vault", "43", false, false)
	if !errors.Is(err, ErrReplayCacheEmpty) {
		t.Fatalf("Start error = %v, want ErrReplayCacheEmpty", err)
	}
}

func waitReplay(t *testing.T, coordinator *ReplayCoordinator, target string, want ReplayStatus) ReplayRecord {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if record, found := coordinator.Get(target, "melink:talk-vault", "43"); found && record.Status == want {
			return record
		}
		time.Sleep(5 * time.Millisecond)
	}
	record, _ := coordinator.Get(target, "melink:talk-vault", "43")
	t.Fatalf("replay status = %q, want %q", record.Status, want)
	return ReplayRecord{}
}

func TestReplayResumesInOrderAndScopesDedupeByTarget(t *testing.T) {
	posts := []CollectedPost{
		{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "oldest"}, Text: "oldest", PublishedAt: time.Date(2026, 8, 1, 1, 0, 0, 0, time.UTC)},
		{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "newer"}, Text: "newer", PublishedAt: time.Date(2026, 8, 1, 2, 0, 0, 0, time.UTC)},
	}
	deliverer := &replayTestDeliverer{failFirst: true}
	coordinator, err := NewReplayCoordinator(ReplayConfig{Path: filepath.Join(t.TempDir(), "collector-replay.json"), History: replayTestHistory{posts: posts}, Deliverer: deliverer})
	if err != nil {
		t.Fatal(err)
	}
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 123}
	if _, err := coordinator.Start(context.Background(), "first", target, "melink:talk-vault", "43", false, false); err != nil {
		t.Fatal(err)
	}
	failed := waitReplay(t, coordinator, "first", ReplayFailed)
	if failed.Completed != 0 || failed.Messages[posts[0].ExternalKey()].Status != ReplayMessagePending {
		t.Fatalf("failed replay ledger = %#v", failed)
	}
	if _, err := coordinator.Start(context.Background(), "first", target, "melink:talk-vault", "43", false, false); err != nil {
		t.Fatal(err)
	}
	completed := waitReplay(t, coordinator, "first", ReplayCompleted)
	if completed.Completed != 2 {
		t.Fatalf("completed = %d, want 2", completed.Completed)
	}
	if got := deliverer.count(); got != 3 {
		t.Fatalf("calls after resume = %d, want 3", got)
	}
	calls := deliverer.snapshot()
	if !strings.Contains(calls[1], "oldest") || !strings.Contains(calls[2], "newer") {
		t.Fatalf("resume delivery order = %#v", calls)
	}
	if _, err := coordinator.Start(context.Background(), "first", target, "melink:talk-vault", "43", false, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if got := deliverer.count(); got != 3 {
		t.Fatalf("completed target replayed messages: %d calls", got)
	}
	if _, err := coordinator.Start(context.Background(), "second", target, "melink:talk-vault", "43", false, false); err != nil {
		t.Fatal(err)
	}
	waitReplay(t, coordinator, "second", ReplayCompleted)
	if got := deliverer.count(); got != 5 {
		t.Fatalf("new target did not receive its independent history: %d calls", got)
	}
}

func TestReplayIncrementalUsesSameTargetLedgerAfterCacheWrite(t *testing.T) {
	mediaRoot := t.TempDir()
	cache, err := NewReplayCacheStore(filepath.Join(t.TempDir(), "collector-replay-cache.json"), mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	oldest := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "oldest"}, Text: "oldest", PublishedAt: time.Date(2026, 8, 1, 1, 0, 0, 0, time.UTC)}
	if err := cache.Store(oldest, nil); err != nil {
		t.Fatal(err)
	}
	deliverer := &replayTestDeliverer{}
	coordinator, err := NewReplayCoordinator(ReplayConfig{Path: filepath.Join(t.TempDir(), "collector-replay.json"), History: cache, Deliverer: deliverer})
	if err != nil {
		t.Fatal(err)
	}
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 123}
	if _, err := coordinator.Start(context.Background(), "first", target, "melink:talk-vault", "43", false, false); err != nil {
		t.Fatal(err)
	}
	waitReplay(t, coordinator, "first", ReplayCompleted)
	newer := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "newer"}, Text: "newer", PublishedAt: time.Date(2026, 8, 1, 2, 0, 0, 0, time.UTC)}
	if err := cache.Store(newer, nil); err != nil {
		t.Fatal(err)
	}
	handled, err := coordinator.DeliverCachedReplay(context.Background(), newer)
	if err != nil {
		t.Fatal(err)
	}
	if !handled {
		t.Fatal("cached increment was not claimed by the selected replay target")
	}
	if got, want := deliverer.count(), 2; got != want {
		t.Fatalf("delivery count = %d, want %d", got, want)
	}
	if calls := deliverer.snapshot(); !strings.Contains(calls[1], "newer") {
		t.Fatalf("incremental delivery = %#v", calls)
	}
	record := waitReplay(t, coordinator, "first", ReplayCompleted)
	if got, want := record.Completed, 2; got != want {
		t.Fatalf("completed ledger entries = %d, want %d", got, want)
	}
}

func TestReplayIncrementalDoesNotAutoStartFailedHistory(t *testing.T) {
	mediaRoot := t.TempDir()
	cache, err := NewReplayCacheStore(filepath.Join(t.TempDir(), "collector-replay-cache.json"), mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	oldest := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "oldest"}, Text: "oldest", PublishedAt: time.Date(2026, 8, 1, 1, 0, 0, 0, time.UTC)}
	if err := cache.Store(oldest, nil); err != nil {
		t.Fatal(err)
	}
	deliverer := &replayTestDeliverer{failFirst: true}
	coordinator, err := NewReplayCoordinator(ReplayConfig{Path: filepath.Join(t.TempDir(), "collector-replay.json"), History: cache, Deliverer: deliverer})
	if err != nil {
		t.Fatal(err)
	}
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 123}
	if _, err := coordinator.Start(context.Background(), "first", target, "melink:talk-vault", "43", false, false); err != nil {
		t.Fatal(err)
	}
	waitReplay(t, coordinator, "first", ReplayFailed)
	newer := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "newer"}, Text: "newer", PublishedAt: time.Date(2026, 8, 1, 2, 0, 0, 0, time.UTC)}
	if err := cache.Store(newer, nil); err != nil {
		t.Fatal(err)
	}
	handled, err := coordinator.DeliverCachedReplay(context.Background(), newer)
	if !errors.Is(err, ErrReplayBlocked) {
		t.Fatalf("blocked replay error = %v, want ErrReplayBlocked", err)
	}
	if !handled {
		t.Fatal("cached increment was not claimed")
	}
	time.Sleep(20 * time.Millisecond)
	if got, want := deliverer.count(), 1; got != want {
		t.Fatalf("failed history was retried automatically: calls = %d, want %d", got, want)
	}
	if record := waitReplay(t, coordinator, "first", ReplayFailed); record.TotalSeen != 1 {
		t.Fatalf("failed history ledger unexpectedly advanced: %#v", record)
	}
}

func TestReplayQueuesLiveCacheUntilActiveHistoryCompletes(t *testing.T) {
	mediaRoot := t.TempDir()
	cache, err := NewReplayCacheStore(filepath.Join(t.TempDir(), "collector-replay-cache.json"), mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	oldest := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "oldest"}, Text: "oldest", PublishedAt: time.Date(2026, 8, 1, 1, 0, 0, 0, time.UTC)}
	if err := cache.Store(oldest, nil); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	deliverer := &replayGateDeliverer{started: started, release: release}
	coordinator, err := NewReplayCoordinator(ReplayConfig{Path: filepath.Join(t.TempDir(), "collector-replay.json"), History: cache, Deliverer: deliverer})
	if err != nil {
		t.Fatal(err)
	}
	target := tasks.Target{Kind: tasks.PeerChannel, ID: 123}
	if _, err := coordinator.Start(context.Background(), "first", target, "melink:talk-vault", "43", false, false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("historical replay did not begin delivery")
	}
	newer := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "newer"}, Text: "newer", PublishedAt: time.Date(2026, 8, 1, 2, 0, 0, 0, time.UTC)}
	if err := cache.Store(newer, nil); err != nil {
		t.Fatal(err)
	}
	handled, err := coordinator.DeliverCachedReplay(context.Background(), newer)
	if err != nil {
		t.Fatal(err)
	}
	if !handled {
		t.Fatal("cached increment was not claimed while history was active")
	}
	close(release)
	waitReplay(t, coordinator, "first", ReplayCompleted)
	calls := deliverer.snapshot()
	if got, want := len(calls), 2; got != want {
		t.Fatalf("queued cache delivery calls = %d, want %d (%#v)", got, want, calls)
	}
	if !strings.Contains(calls[0], "oldest") || !strings.Contains(calls[1], "newer") {
		t.Fatalf("queued cache delivery order = %#v", calls)
	}
}

func TestReplayReportsHistoryReadBeforeFirstDelivery(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	posts := []CollectedPost{{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "oldest"}, Text: "oldest", PublishedAt: time.Date(2026, 8, 1, 1, 0, 0, 0, time.UTC)}}
	deliverer := &replayTestDeliverer{}
	coordinator, err := NewReplayCoordinator(ReplayConfig{Path: filepath.Join(t.TempDir(), "collector-replay.json"), History: replayBlockingHistory{posts: posts, started: started, release: release}, Deliverer: deliverer})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.Start(context.Background(), "first", tasks.Target{Kind: tasks.PeerChannel, ID: 123}, "melink:talk-vault", "43", false, false); err != nil {
		t.Fatal(err)
	}
	released := false
	releaseHistory := func() {
		if !released {
			close(release)
			released = true
		}
	}
	defer func() {
		releaseHistory()
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			record, found := coordinator.Get("first", "melink:talk-vault", "43")
			if found && (record.Status == ReplayCompleted || record.Status == ReplayFailed) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("replay did not begin reading history")
	}
	record, found := coordinator.Get("first", "melink:talk-vault", "43")
	if !found {
		t.Fatal("replay record missing")
	}
	statusWhileReading := record.Status
	deliveriesWhileReading := deliverer.count()
	releaseHistory()
	waitReplay(t, coordinator, "first", ReplayCompleted)
	if got, want := statusWhileReading, ReplayStatus("reading_history"); got != want {
		t.Fatalf("status while history is still loading = %q, want %q", got, want)
	}
	if deliveriesWhileReading != 0 {
		t.Fatalf("deliveries while history is still loading = %d, want 0", deliveriesWhileReading)
	}
}

func TestReplayMarksInterruptedHistoryReadFailedOnLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "collector-replay.json")
	ledger := `{"first\u0000melink:talk-vault\u000043":{"id":"first\u0000melink:talk-vault\u000043","source_key":"melink:talk-vault","room_id":"43","target_id":"first","status":"reading_history","messages":{}}}`
	if err := os.WriteFile(path, []byte(ledger), 0o600); err != nil {
		t.Fatal(err)
	}
	coordinator, err := NewReplayCoordinator(ReplayConfig{Path: path, History: replayTestHistory{}, Deliverer: &replayTestDeliverer{}})
	if err != nil {
		t.Fatal(err)
	}
	record, found := coordinator.Get("first", "melink:talk-vault", "43")
	if !found {
		t.Fatal("replay record missing")
	}
	if got, want := record.Status, ReplayFailed; got != want {
		t.Fatalf("loaded history-read status = %q, want %q", got, want)
	}
	if got, want := record.LastError, "interrupted"; got != want {
		t.Fatalf("loaded history-read error = %q, want %q", got, want)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	persisted := map[string]ReplayRecord{}
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	if got, want := persisted[record.ID].Status, ReplayFailed; got != want {
		t.Fatalf("persisted history-read status = %q, want %q", got, want)
	}
}

func TestReplayMultiTargetIndependentDelivery(t *testing.T) {
	mediaRoot := t.TempDir()
	cache, err := NewReplayCacheStore(filepath.Join(t.TempDir(), "collector-replay-cache.json"), mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	post := CollectedPost{Source: SourceIdentity{Platform: "melink", Account: "43", ContentID: "post-1"}, Text: "hello", PublishedAt: time.Date(2026, 8, 1, 1, 0, 0, 0, time.UTC)}
	if err := cache.Store(post, nil); err != nil {
		t.Fatal(err)
	}
	deliverer := &replayTestDeliverer{}
	coordinator, err := NewReplayCoordinator(ReplayConfig{Path: filepath.Join(t.TempDir(), "collector-replay.json"), History: cache, Deliverer: deliverer})
	if err != nil {
		t.Fatal(err)
	}
	targetA := tasks.Target{Kind: tasks.PeerChannel, ID: 111}
	targetB := tasks.Target{Kind: tasks.PeerChannel, ID: 222}
	idA := replayID("alpha", "melink:talk-vault", "43")
	idB := replayID("beta", "melink:talk-vault", "43")
	coordinator.records[idA] = ReplayRecord{ID: idA, TargetID: "alpha", Target: targetA, SourceKey: "melink:talk-vault", RoomID: "43", Status: ReplayFailed, LastError: "delivery_failed", Messages: map[string]ReplayMessage{}}
	coordinator.records[idB] = ReplayRecord{ID: idB, TargetID: "beta", Target: targetB, SourceKey: "melink:talk-vault", RoomID: "43", Status: ReplayCompleted, Messages: map[string]ReplayMessage{}}

	handled, err := coordinator.DeliverCachedReplay(context.Background(), post)
	if !handled {
		t.Fatal("expected cached post to be handled")
	}
	if !errors.Is(err, ErrReplayBlocked) {
		t.Fatalf("expected ErrReplayBlocked from Target A, got %v", err)
	}
	if got := deliverer.count(); got != 1 {
		t.Fatalf("expected Target B to receive post exactly once while Target A stayed blocked, got %d calls", got)
	}
	recA, _ := coordinator.Get("alpha", "melink:talk-vault", "43")
	if recA.Status != ReplayFailed || recA.Completed != 0 {
		t.Fatalf("Target A should remain failed and untouched: %#v", recA)
	}
	recB, _ := coordinator.Get("beta", "melink:talk-vault", "43")
	if recB.Status != ReplayCompleted || recB.Completed != 1 || recB.Messages[post.ExternalKey()].Status != ReplayMessageCompleted {
		t.Fatalf("Target B should have completed delivery of post-1: %#v", recB)
	}
}
