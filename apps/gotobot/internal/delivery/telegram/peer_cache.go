package telegram

import (
	"context"
	"errors"
	"strconv"
	"strings"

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
	return c.SetPeerCache(c.runtimePeerCache, strconv.FormatInt(self.ID, 10))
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
	if cache == nil {
		return nil, nil
	}
	peer, err := cache.GetPeer(ctx, account, "channel", id)
	if errors.Is(err, store.ErrPeerNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if peer.ID != id || peer.AccessHash == 0 {
		return nil, errors.New("invalid cached telegram channel")
	}
	return &tg.InputPeerChannel{ChannelID: id, AccessHash: peer.AccessHash}, nil
}

func (c *Client) rememberChannel(ctx context.Context, peer *tg.InputPeerChannel, username string) error {
	c.mu.RLock()
	cache, account := c.peerCache, c.peerAccountID
	c.mu.RUnlock()
	if cache == nil {
		return nil
	}
	return cache.PutPeer(ctx, store.Peer{AccountID: account, Kind: "channel", ID: peer.ChannelID, AccessHash: peer.AccessHash, Username: username})
}
