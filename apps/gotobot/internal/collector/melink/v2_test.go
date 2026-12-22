package melink

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	collectors "gotobot/internal/collector"
)

func encodeTestRoomsResp(rooms ...FanTalkRoom) []byte {
	var w protoWriter
	for _, r := range rooms {
		var artist protoWriter
		artist.writeString(1, r.Room.Artist.ArtistUUID)
		artist.writeString(2, r.Room.Artist.TenantUUID)
		artist.writeString(3, r.Room.Artist.Name)
		var room protoWriter
		room.writeString(1, r.Room.TalkRoomUUID)
		room.writeMessage(2, artist.buf)
		var fanRoom protoWriter
		fanRoom.writeMessage(1, room.buf)
		fanRoom.writeBool(2, r.Accessible)
		w.writeMessage(1, fanRoom.buf)
	}
	return w.buf
}

func encodeTestMessagesResp(entries []TimelineEntry, nextCursor string) []byte {
	var w protoWriter
	for _, e := range entries {
		var ew protoWriter
		if e.Message != nil {
			var mw protoWriter
			mw.writeString(1, e.Message.MessageUUID)
			mw.writeString(2, e.Message.TalkRoomUUID)
			mw.writeString(3, e.Message.Body)
			for _, a := range e.Message.Media {
				var aw protoWriter
				aw.writeString(1, a.AssetUUID)
				aw.writeVarint(2, int64(a.MediaType))
				for _, v := range a.Variants {
					var ir protoWriter
					ir.writeString(1, v.Ref.URL)
					ir.writeTimestamp(2, v.Ref.URLExpiresAt)
					ir.writeVarint(3, int64(v.Ref.WidthPX))
					ir.writeVarint(4, int64(v.Ref.HeightPX))
					var vw protoWriter
					vw.writeVarint(1, int64(v.Variant))
					vw.writeMessage(2, ir.buf)
					vw.writeString(3, v.MimeType)
					vw.writeVarint(4, v.ByteSize)
					aw.writeMessage(4, vw.buf)
				}
				mw.writeMessage(4, aw.buf)
			}
			mw.writeTimestamp(5, e.Message.PublishedAt)
			mw.writeBool(8, e.Message.Favorite)
			ew.writeMessage(1, mw.buf)
		}
		if e.MyLetter != nil {
			var lw protoWriter
			lw.writeString(1, e.MyLetter.LetterUUID)
			lw.writeString(5, e.MyLetter.Body)
			ew.writeMessage(2, lw.buf)
		}
		ew.writeTimestamp(3, e.At)
		w.writeMessage(1, ew.buf)
	}
	if nextCursor != "" {
		var pw protoWriter
		pw.writeString(1, nextCursor)
		w.writeMessage(2, pw.buf)
	}
	return w.buf
}

func encodeTestRefreshResp(access, refresh string, accessExp, refreshExp time.Time) []byte {
	var tp protoWriter
	tp.writeString(1, access)
	tp.writeTimestamp(2, accessExp)
	tp.writeString(3, refresh)
	tp.writeTimestamp(4, refreshExp)
	var w protoWriter
	w.writeMessage(1, tp.buf)
	w.writeVarint(2, int64(SessionKindFull))
	return w.buf
}

func TestV2TenantAliasesAndServiceMapping(t *testing.T) {
	if got, err := NormalizeV2Tenant("nme"); err != nil || got.Slug != TenantSlugNotEqualMe {
		t.Fatalf("expected not-equal-me, got %+v err=%v", got, err)
	}
	if got, err := TenantForService(ServiceMELink); err != nil || got.Slug != TenantSlugNotEqualMe {
		t.Fatalf("melink must map to not-equal-me (≠ME LINK), got %+v err=%v", got, err)
	}
	if got, err := TenantForService(ServiceJOYLink); err != nil || got.Slug != TenantSlugNearlyEqualJoy {
		t.Fatalf("joylink must map to nearly-equal-joy (≒JOY LINK), got %+v err=%v", got, err)
	}
	if got, err := TenantForService(ServiceLOVELink); err != nil || got.Slug != TenantSlugEqualLove {
		t.Fatalf("lovelink must map to equal-love (＝LOVE LINK), got %+v err=%v", got, err)
	}
	if _, err := TenantForService("unknown"); err == nil {
		t.Fatal("expected error for unknown service")
	}
	if _, err := NormalizeProtocolVersion("v3"); err == nil {
		t.Fatal("expected error for unsupported protocol_version")
	}
	if _, err := NormalizeProtocolVersion("v1"); err == nil {
		t.Fatal("expected error for retired v1 protocol_version")
	}
	if v, err := NormalizeProtocolVersion(""); err != nil || v != V2ProtocolVersion {
		t.Fatalf("empty protocol_version must default to v2, got %q err=%v", v, err)
	}
}

func TestV2AuthProfileAndWireHeaders(t *testing.T) {
	if p, err := ResolveV2AuthProfile(V2ProfileWeb); err != nil || p.Available {
		t.Fatalf("web profile should be unavailable, got %+v err=%v", p, err)
	}
	var gotTenantOnResolve, gotTenantOnRooms, gotClientHeader, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotClientHeader = r.Header.Get("x-link-client")
		switch r.URL.Path {
		case "/link.api.public.v3.TenantService/ResolveTenant":
			gotTenantOnResolve = r.Header.Get("X-Link-Tenant")
			var tw protoWriter
			tw.writeString(1, "tenant-uuid-love")
			tw.writeString(2, TenantSlugEqualLove)
			tw.writeString(3, "＝LOVE LINK")
			var resp protoWriter
			resp.writeMessage(1, tw.buf)
			w.Header().Set("Content-Type", "application/proto")
			_, _ = w.Write(resp.buf)
		case "/link.api.fan.v3.TalkService/ListTalkRooms":
			gotTenantOnRooms = r.Header.Get("X-Link-Tenant")
			gotAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/proto")
			_, _ = w.Write(encodeTestRoomsResp(FanTalkRoom{
				Room:       TalkRoomInfo{TalkRoomUUID: "room-uuid-1", Artist: ArtistInfo{Name: "Member A"}},
				Accessible: true,
			}))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := NewMemoryV2SessionStore(TenantSlugEqualLove)
	_ = store.Save(V2Session{
		TenantSlug:           TenantSlugEqualLove,
		TenantUUID:           "tenant-uuid-love",
		State:                SessionStateValid,
		AccessToken:          "access-1",
		AccessTokenExpiresAt: time.Now().Add(time.Hour),
		RefreshToken:         "refresh-1",
	})
	client, err := NewV2Client(V2ClientConfig{
		TenantSlug:   TenantSlugEqualLove,
		GatewayURL:   srv.URL,
		SessionStore: store,
		HTTPClient:   srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := client.ResolveTenant(context.Background())
	if err != nil || info.TenantUUID != "tenant-uuid-love" {
		t.Fatalf("ResolveTenant failed: %+v err=%v", info, err)
	}
	if gotTenantOnResolve != "" {
		t.Fatalf("ResolveTenant must not send X-Link-Tenant, got %q", gotTenantOnResolve)
	}
	rooms, err := client.ListTalkRooms(context.Background())
	if err != nil || len(rooms) != 1 || rooms[0].Room.TalkRoomUUID != "room-uuid-1" {
		t.Fatalf("ListTalkRooms failed: %+v err=%v", rooms, err)
	}
	if gotTenantOnRooms != "tenant-uuid-love" || gotAuth != "Bearer access-1" || gotClientHeader != "app=fan; platform=android" {
		t.Fatalf("unexpected headers: tenant=%q auth=%q client=%q", gotTenantOnRooms, gotAuth, gotClientHeader)
	}
}

func TestV2TenantSessionStoreIsolationAndCrashRecovery(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "love-session.json")
	loveStore, err := NewFileV2SessionStore(path, TenantSlugEqualLove)
	if err != nil {
		t.Fatal(err)
	}
	if err := loveStore.Save(V2Session{
		TenantSlug:   TenantSlugEqualLove,
		State:        SessionStateRefreshing,
		AccessToken:  "secret-access",
		RefreshToken: "secret-refresh",
	}); err != nil {
		t.Fatal(err)
	}
	// Cross-tenant load must fail.
	joyStore, err := NewFileV2SessionStore(path, TenantSlugNearlyEqualJoy)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := joyStore.Load(); err == nil {
		t.Fatal("expected tenant mismatch error")
	}
	// Interrupted REFRESHING must recover as UNKNOWN.
	loaded, found, err := loveStore.Load()
	if err != nil || !found || loaded.State != SessionStateUnknown {
		t.Fatalf("expected UNKNOWN recovery, got state=%q found=%v err=%v", loaded.State, found, err)
	}
	summaryJSON, _ := json.Marshal(loaded.PublicSummary())
	if strings.Contains(string(summaryJSON), "secret-access") || strings.Contains(string(summaryJSON), "secret-refresh") {
		t.Fatalf("PublicSummary leaked token: %s", summaryJSON)
	}
}

func TestV2MediaVariantSelectionAndRedaction(t *testing.T) {
	now := time.Now().UTC()
	asset := AssetRef{
		AssetUUID: "asset-1",
		MediaType: MediaTypeImage,
		Variants: []VariantRef{
			{Variant: VariantThumbnail, Ref: ImageRef{URL: "https://cdn.example/thumb.jpg?sig=t", URLExpiresAt: now.Add(time.Hour)}, MimeType: "image/jpeg", ByteSize: 1000},
			{Variant: VariantOriginal, Ref: ImageRef{URL: "https://cdn.example/orig.jpg?sig=o", URLExpiresAt: now.Add(time.Hour)}, MimeType: "image/jpeg", ByteSize: 9000},
			{Variant: VariantDisplay, Ref: ImageRef{URL: "http://insecure.example/disp.jpg"}, MimeType: "image/jpeg", ByteSize: 5000},
		},
	}
	sel := SelectBestVariant(asset)
	if sel.Variant != VariantOriginal || sel.Degraded || sel.MetadataOnly || sel.URL.Reveal() != "https://cdn.example/orig.jpg?sig=o" {
		t.Fatalf("expected ORIGINAL https variant, got %+v", sel)
	}
	if strings.Contains(sel.URL.String(), "sig=o") {
		t.Fatalf("RedactedURL String leaked raw URL: %s", sel.URL.String())
	}
	b, _ := json.Marshal(sel.URL)
	if string(b) != `""` {
		t.Fatalf("RedactedURL MarshalJSON must omit URL, got %s", string(b))
	}

	// Degraded fallback when ORIGINAL missing.
	degraded := SelectBestVariant(AssetRef{
		AssetUUID: "asset-2",
		MediaType: MediaTypeVideo,
		Variants: []VariantRef{
			{Variant: VariantHigh, Ref: ImageRef{URL: "https://cdn.example/high.mp4?sig=h"}, MimeType: "video/mp4", ByteSize: 5000},
		},
	})
	if !degraded.Degraded || degraded.MetadataOnly || degraded.Variant != VariantHigh {
		t.Fatalf("expected degraded HIGH variant, got %+v", degraded)
	}

	// Metadata-only when no HTTPS URL exists.
	metaOnly := SelectBestVariant(AssetRef{
		AssetUUID: "asset-3",
		MediaType: MediaTypeAudio,
		Variants: []VariantRef{
			{Variant: VariantOriginal, Ref: ImageRef{URL: "http://insecure.example/voice.m4a"}, MimeType: "audio/mp4"},
		},
	})
	if !metaOnly.MetadataOnly || !metaOnly.Degraded {
		t.Fatalf("expected metadata-only for non-HTTPS URL, got %+v", metaOnly)
	}
}

func TestV2RefreshSingleFlightAndUnknownSafety(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	var refreshCalls atomic.Int32
	var mode atomic.Value
	mode.Store("ok")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/link.api.public.v3.SessionService/RefreshSession" {
			http.NotFound(w, r)
			return
		}
		refreshCalls.Add(1)
		time.Sleep(30 * time.Millisecond)
		switch mode.Load().(string) {
		case "ok":
			w.Header().Set("Content-Type", "application/proto")
			_, _ = w.Write(encodeTestRefreshResp("access-new", "refresh-new", now.Add(time.Hour), now.Add(24*time.Hour)))
		case "incomplete":
			w.Header().Set("Content-Type", "application/proto")
			_, _ = w.Write(encodeTestRefreshResp("", "refresh-new", now.Add(time.Hour), now.Add(24*time.Hour)))
		}
	}))
	defer srv.Close()

	store := NewMemoryV2SessionStore(TenantSlugEqualLove)
	_ = store.Save(V2Session{
		TenantSlug:            TenantSlugEqualLove,
		State:                 SessionStateValid,
		SessionVersion:        1,
		AccessToken:           "access-old",
		AccessTokenExpiresAt:  now.Add(10 * time.Second), // within 120s skew
		RefreshToken:          "refresh-old",
		RefreshTokenExpiresAt: now.Add(24 * time.Hour),
	})
	client, err := NewV2Client(V2ClientConfig{
		TenantSlug:   TenantSlugEqualLove,
		GatewayURL:   srv.URL,
		SessionStore: store,
		HTTPClient:   srv.Client(),
		Now:          func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	// 10 concurrent calls must trigger exactly 1 refresh RPC.
	var wg sync.WaitGroup
	errs := make([]error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = client.EnsureValidSession(context.Background(), false)
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("goroutine %d failed: %v", i, e)
		}
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 refresh call, got %d", refreshCalls.Load())
	}

	// Incomplete refresh response must transition to UNKNOWN and refuse blind resend.
	mode.Store("incomplete")
	if _, err := client.EnsureValidSession(context.Background(), true); err == nil {
		t.Fatal("expected error on incomplete refresh response")
	}
	if client.SessionSummary().State != SessionStateUnknown {
		t.Fatalf("expected UNKNOWN state, got %s", client.SessionSummary().State)
	}
	before := refreshCalls.Load()
	if _, err := client.EnsureValidSession(context.Background(), true); err == nil {
		t.Fatal("expected safe-stop error while UNKNOWN")
	}
	if refreshCalls.Load() != before {
		t.Fatal("must not resend refresh while UNKNOWN")
	}

	// Storage save failure after refresh must also mark UNKNOWN.
	store2 := NewMemoryV2SessionStore(TenantSlugNearlyEqualJoy)
	_ = store2.Save(V2Session{
		TenantSlug:            TenantSlugNearlyEqualJoy,
		State:                 SessionStateValid,
		AccessToken:           "a",
		AccessTokenExpiresAt:  now.Add(10 * time.Second),
		RefreshToken:          "r",
		RefreshTokenExpiresAt: now.Add(24 * time.Hour),
	})
	client2, _ := NewV2Client(V2ClientConfig{
		TenantSlug:   TenantSlugNearlyEqualJoy,
		GatewayURL:   srv.URL,
		SessionStore: store2,
		HTTPClient:   srv.Client(),
		Now:          func() time.Time { return now },
	})
	mode.Store("ok")
	store2.saveErr = errors.New("disk full")
	if _, err := client2.EnsureValidSession(context.Background(), true); err == nil {
		t.Fatal("expected error when saving refreshed session fails")
	}
	if client2.SessionSummary().State != SessionStateUnknown {
		t.Fatalf("expected UNKNOWN after save failure, got %s", client2.SessionSummary().State)
	}
}

func TestV2CollectorPaginationBaselineResumeAndDedup(t *testing.T) {
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	var failPage2 atomic.Bool
	var pages [][]TimelineEntry
	var cursors []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/proto")
		switch r.URL.Path {
		case "/link.api.fan.v3.TalkService/ListTalkRooms":
			_, _ = w.Write(encodeTestRoomsResp(FanTalkRoom{
				Room:       TalkRoomInfo{TalkRoomUUID: "room-uuid-1", Artist: ArtistInfo{Name: "Member"}},
				Accessible: true,
			}))
		case "/link.api.fan.v3.TalkService/ListMessages":
			var reqCursor string
			_ = iterateFields(body, func(field, wire int, _ uint64, raw []byte) error {
				if field == 5 && wire == 2 {
					return iterateFields(raw, func(pf, pw int, _ uint64, pr []byte) error {
						if pf == 2 && pw == 2 {
							reqCursor = string(pr)
						}
						return nil
					})
				}
				return nil
			})
			switch reqCursor {
			case "":
				_, _ = w.Write(encodeTestMessagesResp(pages[0], cursors[0]))
			case "cur-empty":
				if failPage2.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"code":"unavailable","message":"temp"}`))
					return
				}
				// Empty page WITH next_cursor must continue!
				_, _ = w.Write(encodeTestMessagesResp(nil, cursors[1]))
			case "cur-dup":
				// Repeating a previously visited cursor must stop safely.
				_, _ = w.Write(encodeTestMessagesResp(pages[1], "cur-dup"))
			default:
				_, _ = w.Write(encodeTestMessagesResp(nil, ""))
			}
		}
	}))
	defer srv.Close()

	store := NewMemoryV2SessionStore(TenantSlugNotEqualMe)
	_ = store.Save(V2Session{
		TenantSlug:           TenantSlugNotEqualMe,
		TenantUUID:           "tenant-uuid",
		State:                SessionStateValid,
		AccessToken:          "tok",
		AccessTokenExpiresAt: time.Now().Add(time.Hour),
	})
	client, err := NewV2Client(V2ClientConfig{
		TenantSlug:   TenantSlugNotEqualMe,
		GatewayURL:   srv.URL,
		SessionStore: store,
		HTTPClient:   srv.Client(),
		MaxAttempts:  1,
	})
	if err != nil {
		t.Fatal(err)
	}
	col, err := NewV2Collector(V2CollectorConfig{
		Platform:  ServiceMELink,
		AccountID: "acct-1",
		Client:    client,
		RoomIDs:   []string{"room-uuid-1"},
		PageSize:  2,
		Now:       func() time.Time { return t0 },
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. First switch from legacy v1 numeric cursor must baseline without backfilling.
	pages = [][]TimelineEntry{
		{{Message: &V2Message{MessageUUID: "msg-0", Body: "old"}, At: t0}},
		{},
	}
	cursors = []string{"", ""}
	baseRes, err := col.Fetch(context.Background(), collectors.CollectorState{Cursor: `{"rooms":{"43":{"seen_ids":["999"]}}}`})
	if err != nil {
		t.Fatalf("baseline fetch failed: %v", err)
	}
	if len(baseRes.Posts) != 0 {
		t.Fatalf("first v2 switch must not backfill old messages, got %d", len(baseRes.Posts))
	}

	// 2. Interruption on page 2 returns checkpoint cursor; resume continues through
	// empty page with next_cursor and stops safely on repeated cursor.
	pages = [][]TimelineEntry{
		{
			{Message: &V2Message{MessageUUID: "msg-1", Body: "new 1", PublishedAt: t0.Add(time.Minute)}},
			{MyLetter: &V2SentLetter{LetterUUID: "let-1", Body: "fan letter"}},
		},
		{
			{Message: &V2Message{MessageUUID: "msg-2", Body: "new 2", PublishedAt: t0.Add(2 * time.Minute)}},
		},
	}
	cursors = []string{"cur-empty", "cur-dup"}
	failPage2.Store(true)
	partialRes, err := col.Fetch(context.Background(), collectors.CollectorState{Cursor: baseRes.Cursor})
	if err == nil {
		t.Fatal("expected error when page 2 fails")
	}
	if len(partialRes.Posts) != 1 || partialRes.Posts[0].Source.ContentID != "msg-1" {
		t.Fatalf("expected msg-1 collected before failure, got %+v", partialRes.Posts)
	}

	failPage2.Store(false)
	resumed, err := col.Fetch(context.Background(), collectors.CollectorState{Cursor: partialRes.Cursor})
	if err != nil {
		t.Fatalf("resume fetch failed: %v", err)
	}
	if len(resumed.Posts) != 1 || resumed.Posts[0].Source.ContentID != "msg-2" {
		t.Fatalf("expected msg-2 after resuming through empty page, got %+v", resumed.Posts)
	}

	// 3. Re-running with same content yields 0 duplicates.
	dupRes, err := col.Fetch(context.Background(), collectors.CollectorState{Cursor: resumed.Cursor})
	if err != nil || len(dupRes.Posts) != 0 {
		t.Fatalf("expected 0 duplicate posts, got %d err=%v", len(dupRes.Posts), err)
	}
}

func TestV2StageTaggedErrorsAndPreviewSwitch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":"permission_denied","message":"terms","details":[{"debug":{"reason":"CONSENT_REQUIRED"}}]}`))
	}))
	defer srv.Close()

	store := NewMemoryV2SessionStore(TenantSlugEqualLove)
	client, _ := NewV2Client(V2ClientConfig{
		TenantSlug:   TenantSlugEqualLove,
		GatewayURL:   srv.URL,
		SessionStore: store,
		HTTPClient:   srv.Client(),
	})
	_, err := client.ResolveTenant(context.Background())
	var verr *V2Error
	if !errors.As(err, &verr) || verr.Stage != StageGatewayPrecheck || !verr.IsForbidden() || !verr.RequiresReauth() {
		t.Fatalf("unexpected error classification: %v", err)
	}

	p1 := PreviewV2Switch(ServiceMELink, "me", "v2", V2Session{}, false)
	if p1.CanSwitch || p1.TenantSlug != TenantSlugNotEqualMe || p1.ActionRequired != "needs_official_relogin" {
		t.Fatalf("unexpected preview for melink missing session: %+v", p1)
	}
	p2 := PreviewV2Switch(ServiceJOYLink, "joy", "v2", V2Session{State: SessionStateValid}, true)
	if !p2.CanSwitch || p2.TenantSlug != TenantSlugNearlyEqualJoy {
		t.Fatalf("unexpected preview for joylink valid session: %+v", p2)
	}
	p3 := PreviewV2Switch(ServiceMELink, "me", "v2", V2Session{State: SessionStateUnknown}, true)
	if p3.CanSwitch || p3.ActionRequired != "manual_check_unknown_refresh_state" {
		t.Fatalf("unexpected preview for UNKNOWN session: %+v", p3)
	}
}

func TestV2EnsureInitialLoginUsesConfiguredCredsOnlyWhenLoggedOut(t *testing.T) {
	if got := NormalizeService(ServiceLOVELink); got != ServiceLOVELink {
		t.Fatalf("NormalizeService(lovelink) = %q, want %q", got, ServiceLOVELink)
	}
	var resolveCalls atomic.Int32
	var loginCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/link.api.public.v3.TenantService/ResolveTenant":
			resolveCalls.Add(1)
			var tw protoWriter
			tw.writeString(1, "tenant-uuid-nme")
			tw.writeString(2, TenantSlugNotEqualMe)
			var rw protoWriter
			rw.writeMessage(1, tw.buf)
			_, _ = w.Write(rw.buf)
		case "/link.api.public.v3.SessionService/LoginWithPassword":
			loginCalls.Add(1)
			var tp protoWriter
			tp.writeString(1, "access-v2")
			tp.writeTimestamp(2, time.Now().Add(time.Hour))
			tp.writeString(3, "refresh-v2")
			tp.writeTimestamp(4, time.Now().Add(24*time.Hour))
			var fs protoWriter
			fs.writeMessage(1, tp.buf)
			fs.writeString(2, "fan-acc-1")
			fs.writeString(3, "tenant-uuid-nme")
			fs.writeVarint(5, int64(SessionKindFull))
			var rw protoWriter
			rw.writeMessage(1, fs.buf)
			_, _ = w.Write(rw.buf)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. LOGGED_OUT with VPS creds performs ResolveTenant + LoginWithPassword once.
	store := NewMemoryV2SessionStore(TenantSlugNotEqualMe)
	client, err := NewV2Client(V2ClientConfig{
		TenantSlug:   TenantSlugNotEqualMe,
		GatewayURL:   srv.URL,
		SessionStore: store,
		HTTPClient:   srv.Client(),
		Username:     "user@example.com",
		Password:     "secret-pass",
	})
	if err != nil {
		t.Fatalf("NewV2Client: %v", err)
	}
	if err := client.EnsureInitialLogin(context.Background()); err != nil {
		t.Fatalf("EnsureInitialLogin(LOGGED_OUT): %v", err)
	}
	if resolveCalls.Load() != 1 || loginCalls.Load() != 1 {
		t.Fatalf("expected 1 resolve and 1 login call, got resolve=%d login=%d", resolveCalls.Load(), loginCalls.Load())
	}
	if sum := client.SessionSummary(); sum.State != SessionStateValid {
		t.Fatalf("expected VALID session after initial login, got %+v", sum)
	}

	// 2. UNKNOWN / SAFE_STOPPED / REAUTH_REQUIRED must NEVER send LoginWithPassword.
	for _, blocked := range []V2SessionState{SessionStateUnknown, SessionStateSafeStopped, SessionStateReauthRequired} {
		s := NewMemoryV2SessionStore(TenantSlugNotEqualMe)
		_ = s.Save(V2Session{
			TenantSlug:      TenantSlugNotEqualMe,
			State:           blocked,
			LastErrorReason: "test_block",
		})
		c, err := NewV2Client(V2ClientConfig{
			TenantSlug:   TenantSlugNotEqualMe,
			GatewayURL:   srv.URL,
			SessionStore: s,
			HTTPClient:   srv.Client(),
			Username:     "user@example.com",
			Password:     "secret-pass",
		})
		if err != nil {
			t.Fatalf("NewV2Client(%s): %v", blocked, err)
		}
		if err := c.EnsureInitialLogin(context.Background()); err == nil {
			t.Fatalf("expected error for state %s", blocked)
		}
	}
	if loginCalls.Load() != 1 {
		t.Fatalf("expected no extra LoginWithPassword calls on blocked states, got %d", loginCalls.Load())
	}
}
