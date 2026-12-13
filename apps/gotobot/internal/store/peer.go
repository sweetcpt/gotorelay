package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

var ErrPeerNotFound = errors.New("telegram peer not found")

type Peer struct {
	AccountID, Kind string
	ID, AccessHash  int64
	Username, Title string
	UpdatedAt       int64
}

func (s *Store) PutPeer(ctx context.Context, p Peer) error {
	if strings.TrimSpace(p.AccountID) == "" || p.ID == 0 || (p.Kind != "user" && p.Kind != "channel" && p.Kind != "chat") {
		return errors.New("invalid telegram peer identity")
	}
	if (p.Kind == "user" || p.Kind == "channel") && p.AccessHash == 0 {
		return errors.New("telegram peer access hash is required")
	}
	p.UpdatedAt = time.Now().UTC().Unix()
	_, err := s.write.ExecContext(ctx, `INSERT INTO telegram_peers(account_id,peer_kind,peer_id,access_hash,username,title,updated_at) VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(account_id,peer_kind,peer_id) DO UPDATE SET access_hash=excluded.access_hash,username=CASE WHEN excluded.username='' THEN telegram_peers.username ELSE excluded.username END,title=CASE WHEN excluded.title='' THEN telegram_peers.title ELSE excluded.title END,updated_at=excluded.updated_at`, p.AccountID, p.Kind, p.ID, p.AccessHash, p.Username, p.Title, p.UpdatedAt)
	return err
}

func (s *Store) GetPeer(ctx context.Context, accountID, kind string, id int64) (Peer, error) {
	if strings.TrimSpace(accountID) == "" || id == 0 {
		return Peer{}, errors.New("invalid telegram peer identity")
	}
	var p Peer
	err := s.read.QueryRowContext(ctx, `SELECT account_id,peer_kind,peer_id,access_hash,username,title,updated_at FROM telegram_peers WHERE account_id=? AND peer_kind=? AND peer_id=?`, accountID, kind, id).Scan(&p.AccountID, &p.Kind, &p.ID, &p.AccessHash, &p.Username, &p.Title, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Peer{}, ErrPeerNotFound
	}
	if err != nil {
		return Peer{}, err
	}
	if (p.Kind == "user" || p.Kind == "channel") && p.AccessHash == 0 {
		return Peer{}, ErrPeerNotFound
	}
	return p, nil
}
