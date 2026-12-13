package ops

import "testing"

func TestImportLegacySourcesIsIdempotentAndPreservesExisting(t *testing.T) {
	ids := []string{"existing", "new-1", "new-2"}
	r := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { id := ids[0]; ids = ids[1:]; return id }})
	existing, err := r.Create(Source{Platform: "x", AccountID: "alice", TargetURL: "https://x.com/alice", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	report := r.ImportLegacySources([]Source{
		{Platform: "x", AccountID: "alice", TargetURL: "https://x.com/alice", Enabled: false},
		{Platform: "instagram", AccountID: "bob", TargetURL: "https://instagram.com/bob", Enabled: true},
		{Platform: "streamlink", AccountID: "live", TargetURL: "https://example.com/live", Enabled: true},
	})
	if report.Imported != 2 || report.Existing != 1 || report.Skipped != 0 {
		t.Fatalf("report=%+v", report)
	}
	got, _ := r.Get(existing.ID)
	if got.Revision != existing.Revision || got.Enabled != existing.Enabled {
		t.Fatalf("existing mutated: before=%+v after=%+v", existing, got)
	}
	report = r.ImportLegacySources([]Source{{Platform: "instagram", AccountID: "bob", TargetURL: "https://instagram.com/bob", Enabled: true}})
	if report.Imported != 0 || report.Existing != 1 {
		t.Fatalf("second report=%+v", report)
	}
}

func TestImportLegacySourcesSkipsInvalidAndNeverPersistsSecretMarkers(t *testing.T) {
	r := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { return "id" }})
	report := r.ImportLegacySources([]Source{
		{Platform: "streamlink", AccountID: "bad", TargetURL: "https://example.com/live?token=SECRET", DisplayName: "public"},
		{Platform: "tiktoklive", AccountID: "room", Enabled: true},
		{Platform: "showroom", AccountID: "room", RoomID: "room", Enabled: true},
	})
	if report.Skipped != 2 || report.Imported != 1 {
		t.Fatalf("report=%+v", report)
	}
	for _, source := range r.ListAll(true) {
		if source.TargetURL == "https://example.com/live?token=SECRET" {
			t.Fatalf("secret persisted: %+v", source)
		}
	}
}
