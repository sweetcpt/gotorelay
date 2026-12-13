package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestPeerCachePersistsAndIsAccountScoped(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	entry := Peer{AccountID: "account-a", Kind: "channel", ID: 123, AccessHash: 456, Username: "channel"}
	if err = s.PutPeer(ctx, entry); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.GetPeer(ctx, "account-a", "channel", 123)
	if err != nil || got.AccessHash != 456 {
		t.Fatalf("peer=%+v err=%v", got, err)
	}
	if _, err = s.GetPeer(ctx, "account-b", "channel", 123); !errors.Is(err, ErrPeerNotFound) {
		t.Fatalf("other account accessed peer: %v", err)
	}
	if err = s.PutPeer(ctx, Peer{AccountID: "account-b", Kind: "channel", ID: 123, AccessHash: 789}); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetPeer(ctx, "account-a", "channel", 123)
	if err != nil || got.AccessHash != 456 {
		t.Fatalf("another account overwrote hash: %+v %v", got, err)
	}
	entry.AccessHash = 0
	if err = s.PutPeer(ctx, entry); err == nil {
		t.Fatal("zero access hash cached")
	}
	got, err = s.GetPeer(ctx, "account-a", "channel", 123)
	if err != nil || got.AccessHash != 456 {
		t.Fatalf("valid hash lost: %+v %v", got, err)
	}
}

func TestPeerSchemaUpgradeDoesNotTrustUnscopedLegacyHash(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(ctx, `CREATE TABLE telegram_peers(peer_kind TEXT NOT NULL,peer_id INTEGER NOT NULL,access_hash INTEGER NOT NULL DEFAULT 0,username TEXT NOT NULL DEFAULT '',title TEXT NOT NULL DEFAULT '',updated_at INTEGER NOT NULL,PRIMARY KEY(peer_kind,peer_id)); INSERT INTO telegram_peers(peer_kind,peer_id,access_hash,updated_at) VALUES('channel',123,456,1)`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.GetPeer(ctx, "account-a", "channel", 123); !errors.Is(err, ErrPeerNotFound) {
		t.Fatalf("unscoped hash was trusted: %v", err)
	}
	var n int
	if err = s.read.QueryRowContext(ctx, `SELECT count(*) FROM telegram_peers WHERE account_id='' AND peer_id=123`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("legacy row count=%d err=%v", n, err)
	}
}
