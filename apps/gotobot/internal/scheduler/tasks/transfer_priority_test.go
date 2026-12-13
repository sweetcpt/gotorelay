package tasks

import (
	"reflect"
	"testing"
	"time"
)

func TestSourcePriorityUsesSpecificRulesAndStablePersonID(t *testing.T) {
	rules := []SourcePriorityRule{
		{Site: "youtube", Priority: 1},
		{PersonID: "person-a", Priority: 2},
		{Site: "youtube", PersonID: "person-a", Priority: 3},
		{Site: "youtube", Account: "UC-example", Priority: 4},
	}
	cases := []struct {
		source RouteSource
		person string
		want   int
	}{
		{RouteSource{Site: " YouTube ", Account: "UC-Example"}, "person-a", 4},
		{RouteSource{Site: "youtube", Account: "another"}, "person-a", 3},
		{RouteSource{Site: "showroom", Account: "room-a"}, "person-a", 2},
		{RouteSource{Site: "youtube", Account: "unbound"}, "", 1},
		{RouteSource{Site: "showroom", Account: "unbound"}, "", 0},
	}
	for _, tc := range cases {
		if got := MatchSourcePriority(rules, tc.source, tc.person); got != tc.want {
			t.Errorf("source=%+v person=%q priority=%d want %d", tc.source, tc.person, got, tc.want)
		}
	}
}

func TestDeliveryPriorityOrdersReadyTargetsWithoutMovingDependencies(t *testing.T) {
	deliveries := []Delivery{
		{TargetID: "tg", Platform: PlatformTelegram, DependsOn: []string{"bili"}},
		{TargetID: "drive", Platform: PlatformOpenList},
		{TargetID: "bili", Platform: PlatformBilibili},
		{TargetID: "acf", Platform: PlatformAcfun},
	}
	order := []Platform{PlatformTelegram, PlatformBilibili, PlatformAcfun, PlatformOpenList}
	got := PrioritizedDeliveryIndices(deliveries, order)
	if want := []int{2, 0, 3, 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("indices=%v want %v", got, want)
	}
	if deliveries[0].TargetID != "tg" {
		t.Fatal("original delivery slice changed")
	}
}

func TestClaimNextDispatchHonorsPriorityOnlyAmongDueRecords(t *testing.T) {
	ledger := newQueueTestLedger(t)
	now := time.Now().UTC()
	for _, item := range []struct {
		id string
		at time.Time
	}{{"older", now.Add(-time.Minute)}, {"preferred", now}, {"cooling-down", now.Add(time.Hour)}} {
		record := queueTestRecord(item.id)
		record.Queue = QueueMetadata{State: QueueScheduled, Generation: 1, ScheduledAt: item.at}
		if _, _, err := ledger.CreateOrGet(record); err != nil {
			t.Fatal(err)
		}
	}
	rank := func(task Task) int {
		if task.ID == "cooling-down" {
			return 9
		}
		if task.ID == "preferred" {
			return 5
		}
		return 0
	}
	for _, want := range []string{"preferred", "older"} {
		record, found, err := ledger.ClaimNextDispatchByPriority(now, time.Minute, true, rank)
		if err != nil || !found || record.ID != want {
			t.Fatalf("record=%s found=%v err=%v want=%s", record.ID, found, err, want)
		}
	}
}

func TestDispatchPrioritySurvivesAmbiguousEnqueueUntilGenerationChanges(t *testing.T) {
	ledger := newQueueTestLedger(t)
	now := time.Now().UTC()
	if _, _, err := ledger.CreateOrGetQueued(queueTestRecord("waiting"), now); err != nil {
		t.Fatal(err)
	}
	claim := func(rank int) Record {
		t.Helper()
		record, found, err := ledger.ClaimNextDispatchByPriority(now, time.Minute, true, func(Task) int { return rank })
		if err != nil || !found {
			t.Fatalf("dispatch: found=%t err=%v", found, err)
		}
		return record
	}
	first := claim(2)
	if _, err := ledger.MarkQueueDispatchFailed(first.ID, first.Queue.Generation, first.Queue.LeaseUntil, nil, now); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewLedger(ledger.path)
	if err != nil {
		t.Fatal(err)
	}
	ledger = reopened
	retry := claim(8)
	if retry.Queue.Priority != 2 || retry.Queue.Generation != first.Queue.Generation {
		t.Fatalf("same-generation retry changed its Redis queue: %+v", retry.Queue)
	}
	if _, _, err := ledger.RecoverQueueOnStartup(now); err != nil {
		t.Fatal(err)
	}
	if next := claim(8); next.Queue.Priority != 8 || next.Queue.Generation == first.Queue.Generation {
		t.Fatalf("new generation did not take the new priority: %+v", next.Queue)
	}
}
