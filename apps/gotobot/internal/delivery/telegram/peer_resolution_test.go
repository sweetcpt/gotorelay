package telegram

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/tg"
	"gotobot/internal/config"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/store"
)

func TestChannelPeerRequiresValidAccessHash(t *testing.T) {
	c := &Client{sender: message.NewSender(nil)}
	if peer, err := c.resolvePeer(context.Background(), tasks.Target{Kind: tasks.PeerChannel, ID: 123}); err == nil {
		t.Fatalf("unresolved channel returned peer %T", peer)
	}
	peer, err := c.resolvePeer(context.Background(), tasks.Target{Kind: tasks.PeerChannel, ID: 123, AccessHash: 456})
	if err != nil {
		t.Fatal(err)
	}
	channel, ok := peer.(*tg.InputPeerChannel)
	if !ok || channel.ChannelID != 123 || channel.AccessHash != 456 {
		t.Fatalf("wrong peer: %#v", peer)
	}
}

func TestRuntimePeerCacheUsesAuthenticatedAccount(t *testing.T) {
	ctx := context.Background()
	cache, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	c := NewClientWithPeerCache(config.Config{}, nil, cache)
	if c.peerCache != nil || c.peerAccountID != "" {
		t.Fatal("cache bound before authentication")
	}
	if err := c.bindRuntimePeerCache(nil); err == nil {
		t.Fatal("accepted missing authenticated identity")
	}
	if err := c.bindRuntimePeerCache(&tg.User{ID: 101}); err != nil {
		t.Fatal(err)
	}
	if err := c.rememberChannel(ctx, &tg.InputPeerChannel{ChannelID: 123, AccessHash: 456}, ""); err != nil {
		t.Fatal(err)
	}
	if err := c.bindRuntimePeerCache(&tg.User{ID: 102}); err != nil {
		t.Fatal(err)
	}
	if peer, err := c.loadCachedChannel(ctx, 123); err != nil || peer != nil {
		t.Fatalf("cross-account hash: %v, %v", peer, err)
	}
	if err := c.bindRuntimePeerCache(&tg.User{ID: 101}); err != nil {
		t.Fatal(err)
	}
	if peer, err := c.loadCachedChannel(ctx, 123); err != nil || peer == nil || peer.AccessHash != 456 {
		t.Fatalf("persisted account hash: %v, %v", peer, err)
	}
}

func TestChannelHashPersistsAcrossClientsAndIsAccountScoped(t *testing.T) {
	ctx := context.Background()
	cache, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	c := &Client{sender: message.NewSender(nil)}
	if err = c.SetPeerCache(cache, "bot-a"); err != nil {
		t.Fatal(err)
	}
	err = savePeerEntities(ctx, cache, "bot-a", &tg.Updates{
		Chats: []tg.ChatClass{&tg.Channel{ID: 123, AccessHash: 456}},
	})
	if err != nil {
		t.Fatal(err)
	}
	c2 := &Client{sender: message.NewSender(nil)}
	if err = c2.SetPeerCache(cache, "bot-a"); err != nil {
		t.Fatal(err)
	}
	peer, err := c2.resolvePeer(ctx, tasks.Target{Kind: tasks.PeerChannel, ID: 123})
	if err != nil {
		t.Fatal(err)
	}
	if channel, ok := peer.(*tg.InputPeerChannel); !ok || channel.AccessHash != 456 {
		t.Fatalf("wrong cached peer: %#v", peer)
	}
	c3 := &Client{sender: message.NewSender(nil)}
	if err = c3.SetPeerCache(cache, "bot-b"); err != nil {
		t.Fatal(err)
	}
	if _, err = c3.resolvePeer(ctx, tasks.Target{Kind: tasks.PeerChannel, ID: 123}); err == nil {
		t.Fatal("hash reused across bot accounts")
	}
}

type fixedPeerResolver struct{ peer tg.InputPeerClass }

func (r fixedPeerResolver) ResolveDomain(context.Context, string) (tg.InputPeerClass, error) {
	return r.peer, nil
}
func (r fixedPeerResolver) ResolvePhone(context.Context, string) (tg.InputPeerClass, error) {
	return r.peer, nil
}

func TestChannelUsernameMustMatchFrozenTarget(t *testing.T) {
	for _, tc := range []struct {
		name      string
		peer      tg.InputPeerClass
		wantError bool
	}{
		{"matching", &tg.InputPeerChannel{ChannelID: 123, AccessHash: 456}, false},
		{"different", &tg.InputPeerChannel{ChannelID: 124, AccessHash: 456}, true},
		{"missing hash", &tg.InputPeerChannel{ChannelID: 123}, true},
		{"wrong kind", &tg.InputPeerUser{UserID: 123, AccessHash: 456}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Client{sender: message.NewSender(nil).WithResolver(fixedPeerResolver{peer: tc.peer})}
			_, err := c.resolvePeer(context.Background(), tasks.Target{Kind: tasks.PeerChannel, ID: 123, Username: "sample"})
			if (err != nil) != tc.wantError {
				t.Fatalf("err=%v wantError=%v", err, tc.wantError)
			}
		})
	}
}
