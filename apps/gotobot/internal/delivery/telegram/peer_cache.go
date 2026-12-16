package telegram

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	"gotobot/internal/config"
	"gotobot/internal/store"
)

type PeerCache interface {
	GetPeer(context.Context, string, string, int64) (store.Peer, error)
	PutPeer(context.Context, store.Peer) error
}

// NewClientWithPeerCache defers account binding until MTProto authentication.
// The cache cannot be used until the server has returned the current user.
func NewClientWithPeerCache(cfg config.Config, handler *Handler, cache PeerCache) *Client {
	c := NewClient(cfg, handler)
	c.runtimePeerCache = cache
	return c
}

func (c *Client) bindRuntimePeerCache(self *tg.User) error {
	if self == nil || self.ID <= 0 {
		return errors.New("authenticated Telegram account identity unavailable")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.peerCache = c.runtimePeerCache
	c.peerAccountID = strconv.FormatInt(self.ID, 10)
	c.peerAccountBot = self.Bot
	return nil
}

// SetPeerCache binds hashes to the authenticated Telegram account identity.
func (c *Client) SetPeerCache(cache PeerCache, accountID string) error {
	accountID = strings.TrimSpace(accountID)
	if cache != nil && accountID == "" {
		return errors.New("telegram peer cache requires an account identity")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.peerCache = cache
	c.peerAccountID = accountID
	return nil
}

func (c *Client) loadCachedChannel(ctx context.Context, id int64) (*tg.InputPeerChannel, error) {
	c.mu.RLock()
	cache, account := c.peerCache, c.peerAccountID
	c.mu.RUnlock()
	peer, err := loadPeer(ctx, cache, account, "channel", id)
	if peer == nil {
		return nil, err
	}
	return peer.(*tg.InputPeerChannel), err
}

func loadPeer(ctx context.Context, cache PeerCache, account, kind string, id int64) (tg.InputPeerClass, error) {
	if cache == nil {
		return nil, nil
	}
	peer, err := cache.GetPeer(ctx, account, kind, id)
	if errors.Is(err, store.ErrPeerNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if peer.AccountID != account || peer.Kind != kind || peer.ID != id || peer.AccessHash == 0 {
		return nil, errors.New("invalid cached telegram peer")
	}
	if time.Since(time.Unix(peer.UpdatedAt, 0)) >= peerCacheTTL {
		return nil, nil
	}
	if kind == "user" {
		return &tg.InputPeerUser{UserID: id, AccessHash: peer.AccessHash}, nil
	}
	return &tg.InputPeerChannel{ChannelID: id, AccessHash: peer.AccessHash}, nil
}

func (c *Client) rememberChannel(ctx context.Context, peer *tg.InputPeerChannel, username string) error {
	c.mu.RLock()
	cache, account := c.peerCache, c.peerAccountID
	c.mu.RUnlock()
	return rememberChannel(ctx, cache, account, peer, username)
}

func rememberChannel(ctx context.Context, cache PeerCache, account string, peer *tg.InputPeerChannel, username string) error {
	if cache == nil {
		return nil
	}
	return cache.PutPeer(ctx, store.Peer{AccountID: account, Kind: "channel", ID: peer.ChannelID, AccessHash: peer.AccessHash, Username: username})
}
