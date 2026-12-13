package ops

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func validSourceFor(platform string) Source {
	s := Source{Platform: platform, AccountID: "acct"}
	s.TargetURL = "https://example.test/channel"
	if platform == "showroom" || platform == "tiktoklive" {
		s.RoomID = "room"
	}
	if platform == "tiktoklive" {
		s.StatusURL = "https://example.test/status"
		s.StatusPath = "$.live"
	}
	return s
}

func TestSourceRegistryCRUDValidationAndState(t *testing.T) {
	ids := []string{"id-1", "id-2"}
	r := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { id := ids[0]; ids = ids[1:]; return id }})
	s, err := r.Create(Source{Platform: " X ", AccountID: " ACC ", DisplayName: "demo", TargetURL: "https://x.example/live", Enabled: true})
	if err != nil || s.ID != "id-1" || s.Platform != "x" || s.AccountID != "acc" || s.State != SourceStatePendingApply || s.Revision != 1 {
		t.Fatalf("create: %#v %v", s, err)
	}
	if _, err = r.Create(Source{Platform: "x", AccountID: "acc", TargetURL: "https://x.example/other"}); !errors.Is(err, ErrSourceDuplicate) {
		t.Fatalf("duplicate err=%v", err)
	}
	if _, err = r.Update(s.ID, Source{Platform: "x", AccountID: "acc", TargetURL: "https://x.example/live", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	got, _ := r.Get(s.ID)
	if got.State != SourceStateDisabled || got.Revision != 2 {
		t.Fatalf("update: %#v", got)
	}
	if err = r.Delete(s.ID); err != nil {
		t.Fatal(err)
	}
	archived, err := r.Get(s.ID)
	if err != nil || archived.State != SourceStateArchived || archived.Enabled || archived.ArchivedAt == nil || archived.Revision != 3 {
		t.Fatalf("archive: %#v %v", archived, err)
	}
	if got := r.List(); len(got) != 0 {
		t.Fatalf("active list contains archived: %#v", got)
	}
	if got := r.ListAll(true); len(got) != 1 || got[0].ID != s.ID {
		t.Fatalf("all list missing archived: %#v", got)
	}
	replacement, err := r.Create(Source{Platform: "x", AccountID: "acc", TargetURL: "https://x.example/replacement"})
	if err != nil || replacement.ID != "id-2" {
		t.Fatalf("replacement after archive: %#v %v", replacement, err)
	}
}

func TestSourceRegistryCanonicalizesSocialURLAccountIDsBeforeDuplicateCheck(t *testing.T) {
	r := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { return "first" }})
	source, err := r.Create(Source{Platform: "x", AccountID: "https://twitter.com/Example_Artist_/", TargetURL: "https://x.com/example_artist_", Enabled: true})
	if err != nil || source.AccountID != "example_artist_" {
		t.Fatalf("canonical source=%#v err=%v", source, err)
	}
	if _, err := r.Create(Source{Platform: "x", AccountID: "@EXAMPLE_ARTIST_", TargetURL: "https://x.com/EXAMPLE_ARTIST_", Enabled: true}); !errors.Is(err, ErrSourceDuplicate) {
		t.Fatalf("same X identity with alternate handle form was not rejected: %v", err)
	}
}

func TestSourceRegistryRejectsSocialUsernameAndTargetURLMismatch(t *testing.T) {
	r := NewSourceRegistry(RegistryOptions{})
	if _, err := r.Create(Source{Platform: "x", AccountID: "alice", TargetURL: "https://x.com/bob", Enabled: true}); !errors.Is(err, ErrSourceInvalid) {
		t.Fatalf("X username/URL mismatch was accepted: %v", err)
	}
	if _, err := r.Create(Source{Platform: "instagram", AccountID: "alice", TargetURL: "https://www.instagram.com/bob/", Enabled: true}); !errors.Is(err, ErrSourceInvalid) {
		t.Fatalf("Instagram username/URL mismatch was accepted: %v", err)
	}
}

func TestSourceRegistryPlatformRequirementsAndURLSafety(t *testing.T) {
	r := NewSourceRegistry(RegistryOptions{})
	for _, s := range []Source{
		{Platform: "youtube"}, {Platform: "showroom"}, {Platform: "melink"},
		{Platform: "tiktoklive", RoomID: "r", StatusURL: "https://s"},
		{Platform: "x", TargetURL: "https://u.example/?q=1"}, {Platform: "x", TargetURL: "https://u.example/#x"},
		{Platform: "x", TargetURL: "https://user:pass@u.example"},
		{Platform: "x", TargetURL: "ftp://u.example/path"},
		{Platform: "x", TargetURL: "file:///tmp/source"},
		{Platform: "x", TargetURL: "javascript://u.example/path"},
	} {
		if _, err := r.Create(s); !errors.Is(err, ErrSourceInvalid) {
			t.Errorf("%s err=%v", s.Platform, err)
		}
	}
}

func TestSourceRegistryRejectsEnabledDisabledStateConflict(t *testing.T) {
	r := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { return "id" }})
	if _, err := r.Create(Source{Platform: "x", AccountID: "acct", TargetURL: "https://example.test/live", Enabled: true, State: SourceStateDisabled}); err != nil {
		t.Fatalf("create should normalize state, got %v", err)
	}
	if _, err := r.SetState("id", SourceStateDisabled); !errors.Is(err, ErrSourceInvalid) {
		t.Fatalf("set disabled on enabled source: %v", err)
	}
	d := t.TempDir()
	p := filepath.Join(d, "sources.json")
	b, _ := json.Marshal([]Source{{ID: "id", Platform: "x", AccountID: "acct", TargetURL: "https://example.test/live", Enabled: true, State: SourceStateDisabled}})
	if err := os.WriteFile(p, b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSourceRegistry(p, RegistryOptions{}); !errors.Is(err, ErrSourceInvalid) {
		t.Fatalf("open conflict: %v", err)
	}
}

func TestSourceRegistryRejectsIDCollisionWithoutOverwrite(t *testing.T) {
	ids := []string{"same", "same", "next"}
	r := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { x := ids[0]; ids = ids[1:]; return x }})
	a, err := r.Create(validSourceFor("x"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.Create(Source{Platform: "instagram", AccountID: "other", TargetURL: "https://example.test/other"})
	if err != nil || b.ID != "next" {
		t.Fatalf("collision retry: %#v %v", b, err)
	}
	got, _ := r.Get(a.ID)
	if got.AccountID != "acct" {
		t.Fatalf("overwritten: %#v", got)
	}
}

func TestOpenSourceRegistryNormalizesAndRejectsMalformedDuplicates(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "sources.json")
	data, _ := json.Marshal([]Source{{ID: "a", Platform: " X ", AccountID: " ACC ", TargetURL: "https://e.test/a"}, {ID: "b", Platform: "x", AccountID: "acc", TargetURL: "https://e.test/b"}})
	_ = os.WriteFile(p, data, 0600)
	if _, err := OpenSourceRegistry(p, RegistryOptions{}); !errors.Is(err, ErrSourceDuplicate) {
		t.Fatalf("duplicate err=%v", err)
	}
	data, _ = json.Marshal([]Source{{ID: "a", Platform: "unknown", AccountID: "acc", TargetURL: "https://e.test/a"}})
	_ = os.WriteFile(p, data, 0600)
	if _, err := OpenSourceRegistry(p, RegistryOptions{}); !errors.Is(err, ErrSourceInvalid) {
		t.Fatalf("unknown err=%v", err)
	}
}

func TestSourceRegistryPreservesRuntimeStateOnUpdate(t *testing.T) {
	r := NewSourceRegistry(RegistryOptions{IDGenerator: func() string { return "id" }})
	in := validSourceFor("youtube")
	in.Enabled = true
	in.State = SourceStateApplied
	s, err := r.Create(in)
	if err != nil {
		t.Fatal(err)
	}
	updated := s
	updated.DisplayName = "changed"
	updated.State = SourceStatePendingApply
	u, err := r.Update(s.ID, updated)
	if err != nil {
		t.Fatal(err)
	}
	if u.State != SourceStateApplied {
		t.Fatalf("state lost: %#v", u)
	}
}

func TestSourceRegistryPersistenceFailureKeepsOldData(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "sources.json")
	r := NewSourceRegistry(RegistryOptions{Path: p, IDGenerator: func() string { return "id" }})
	if _, err := r.Create(validSourceFor("x")); err != nil {
		t.Fatal(err)
	}
	old, _ := os.ReadFile(p)
	bad := filepath.Join(d, "missing", "sources.json")
	r.path = bad
	if err := r.Delete("id"); err == nil {
		t.Fatal("expected persistence failure")
	}
	got, _ := os.ReadFile(p)
	if string(got) != string(old) {
		t.Fatal("old file changed")
	}
}

func TestOpenSourceRegistryRecoversUniqueBackupWhenPrimaryMissing(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "sources.json")
	r := NewSourceRegistry(RegistryOptions{Path: p, IDGenerator: func() string { return "id" }})
	if _, err := r.Create(validSourceFor("x")); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(d, "sources.json.source-registry-backup-crash")
	if err := os.Rename(p, backup); err != nil {
		t.Fatal(err)
	}
	recovered, err := OpenSourceRegistry(p, RegistryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := recovered.Get("id"); err != nil {
		t.Fatalf("recovered source: %v", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("primary not restored: %v", err)
	}
}

func TestOpenSourceRegistryRejectsAmbiguousBackups(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "sources.json")
	for _, suffix := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(d, "sources.json.source-registry-backup-"+suffix), []byte("[]"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := OpenSourceRegistry(p, RegistryOptions{}); err == nil {
		t.Fatal("expected ambiguous backup error")
	}
}

func TestSourceRegistryPersistenceReplacementFailureRestoresOldData(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "sources.json")
	r := NewSourceRegistry(RegistryOptions{Path: p, IDGenerator: func() string { return "id" }})
	if _, err := r.Create(validSourceFor("x")); err != nil {
		t.Fatal(err)
	}
	old, _ := os.ReadFile(p)
	origRename := sourceRegistryRename
	origRemove := sourceRegistryRemove
	defer func() { sourceRegistryRename, sourceRegistryRemove = origRename, origRemove }()
	count := 0
	sourceRegistryRename = func(oldPath, newPath string) error {
		count++
		if count == 1 || count == 3 {
			return errors.New("forced rename failure")
		}
		return origRename(oldPath, newPath)
	}
	if err := r.Delete("id"); err == nil {
		t.Fatal("expected replacement failure")
	}
	got, _ := os.ReadFile(p)
	if string(got) != string(old) {
		t.Fatal("old file was not restored")
	}
}

func TestSourceRegistryPersistenceRecoveryFailureExposesBackup(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "sources.json")
	r := NewSourceRegistry(RegistryOptions{Path: p, IDGenerator: func() string { return "id" }})
	if _, err := r.Create(validSourceFor("x")); err != nil {
		t.Fatal(err)
	}
	origRename := sourceRegistryRename
	origRemove := sourceRegistryRemove
	defer func() { sourceRegistryRename, sourceRegistryRemove = origRename, origRemove }()
	count := 0
	sourceRegistryRename = func(oldPath, newPath string) error {
		count++
		if count == 1 || count == 3 || count == 4 {
			return errors.New("forced rename failure")
		}
		return origRename(oldPath, newPath)
	}
	err := r.Delete("id")
	if err == nil || !strings.Contains(err.Error(), "backup preserved at") {
		t.Fatalf("missing backup location: %v", err)
	}
}

func TestSourceRegistryBoundDeleteAndPersistence(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "sources.json")
	r := NewSourceRegistry(RegistryOptions{Path: p, IsBound: func(string) bool { return true }, IDGenerator: func() string { return "fixed" }})
	s, err := r.Create(Source{Platform: "showroom", AccountID: "room-account", RoomID: "room", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Delete(s.ID); !errors.Is(err, ErrSourceBound) {
		t.Fatalf("bound delete: %v", err)
	}
	if st, _ := os.Stat(p); runtime.GOOS != "windows" && st.Mode().Perm() != 0600 {
		t.Fatalf("mode=%v", st.Mode().Perm())
	}
	r2, err := OpenSourceRegistry(p, RegistryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := r2.Get(s.ID); err != nil || got.RoomID != "room" {
		t.Fatalf("reload: %#v %v", got, err)
	}
}

func TestSourceRegistryArchivePersistsAcrossReopen(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "sources.json")
	r := NewSourceRegistry(RegistryOptions{Path: p, IDGenerator: func() string { return "id" }})
	s, err := r.Create(validSourceFor("x"))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Delete(s.ID); err != nil {
		t.Fatal(err)
	}
	r2, err := OpenSourceRegistry(p, RegistryOptions{IDGenerator: func() string { return "new" }})
	if err != nil {
		t.Fatal(err)
	}
	got, err := r2.Get(s.ID)
	if err != nil || got.State != SourceStateArchived || got.ArchivedAt == nil {
		t.Fatalf("reopen archive: %#v %v", got, err)
	}
	if len(r2.List()) != 0 {
		t.Fatal("archived source returned by active list after reopen")
	}
	if _, err := r2.Create(validSourceFor("x")); err != nil {
		t.Fatalf("replacement after reopen: %v", err)
	}
}

func TestSourceRegistryPreservesAndNormalizesStartDateForAllPlatforms(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "sources.json")
	r := NewSourceRegistry(RegistryOptions{Path: p})

	report := r.ImportLegacySources([]Source{
		{
			Platform:  "tiktok",
			AccountID: "demo_creator_1",
			TargetURL: "https://www.tiktok.com/@demo_creator_1",
			StartDate: " 20260108 ",
			Enabled:   true,
		},
		{
			Platform:  "x",
			AccountID: "alice",
			TargetURL: "https://x.com/alice",
			StartDate: " 2026-11-25T12:00:00Z ",
			Enabled:   true,
		},
	})
	if report.Imported != 2 || report.Skipped != 0 {
		t.Fatalf("import report = %#v", report)
	}
	sources := r.List()
	if len(sources) != 2 {
		t.Fatalf("len(sources) = %d, want 2", len(sources))
	}
	byPlatform := map[string]Source{}
	for _, s := range sources {
		byPlatform[s.Platform] = s
	}
	if byPlatform["tiktok"].StartDate != "20260108" {
		t.Fatalf("tiktok StartDate = %q, want 20260108", byPlatform["tiktok"].StartDate)
	}
	if byPlatform["x"].StartDate != "2026-11-25T12:00:00Z" {
		t.Fatalf("x StartDate = %q, want 2026-11-25T12:00:00Z", byPlatform["x"].StartDate)
	}

	updated := byPlatform["tiktok"]
	updated.StartDate = " 20260201 "
	got, err := r.Update(updated.ID, updated)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got.StartDate != "20260201" {
		t.Fatalf("updated StartDate = %q, want 20260201", got.StartDate)
	}

	reopened, err := OpenSourceRegistry(p, RegistryOptions{})
	if err != nil {
		t.Fatalf("OpenSourceRegistry: %v", err)
	}
	persisted, err := reopened.Get(updated.ID)
	if err != nil || persisted.StartDate != "20260201" {
		t.Fatalf("reopened tiktok source = %#v, err=%v", persisted, err)
	}
}
