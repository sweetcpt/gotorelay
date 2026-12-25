package ops

import "testing"

func TestReconcileNativeAppliedSourceStates(t *testing.T) {
	reg := NewSourceRegistry(RegistryOptions{})
	s1, err := reg.Create(Source{Platform: "showroom", AccountID: "room-1", RoomID: "room-1", TargetURL: "https://www.showroom-live.com/r/room-1", Enabled: true})
	if err != nil {
		t.Fatalf("create showroom source: %v", err)
	}
	if s1.State != SourceStatePendingApply {
		t.Fatalf("new source state = %s, want pending_apply", s1.State)
	}
	s2, err := reg.Create(Source{Platform: "showroom", AccountID: "room-2", RoomID: "room-2", TargetURL: "https://www.showroom-live.com/r/room-2", Enabled: true})
	if err != nil {
		t.Fatalf("create second showroom source: %v", err)
	}
	// A non-showroom source must never be auto-promoted by this path.
	s3, err := reg.Create(Source{Platform: "x", AccountID: "acct-x", TargetURL: "https://x.example/acct-x", Enabled: true})
	if err != nil {
		t.Fatalf("create x source: %v", err)
	}

	d := &Dashboard{sourceRegistry: reg}
	promoted := d.ReconcileNativeAppliedSourceStates(
		[]string{"showroom:room-1", "showroom:room-2", "x:acct-x"},
		[]string{"showroom:room-2"},
	)
	if promoted != 1 {
		t.Fatalf("promoted = %d, want 1 (only room-1 active & not paused)", promoted)
	}
	got1, _ := reg.Get(s1.ID)
	if got1.State != SourceStateApplied {
		t.Fatalf("room-1 state = %s, want applied", got1.State)
	}
	got2, _ := reg.Get(s2.ID)
	if got2.State != SourceStatePendingApply {
		t.Fatalf("paused room-2 state = %s, want pending_apply", got2.State)
	}
	got3, _ := reg.Get(s3.ID)
	if got3.State != SourceStatePendingApply {
		t.Fatalf("non-showroom state = %s, want pending_apply", got3.State)
	}
}
