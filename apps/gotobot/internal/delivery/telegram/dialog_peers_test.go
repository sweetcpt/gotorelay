package telegram

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/tg"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/store"
)

type dialogInvoker func(context.Context, bin.Encoder, bin.Decoder) error

func (invoke dialogInvoker) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	return invoke(ctx, input, output)
}

func TestDialogDiscoveryPersistsAcrossPagesAndUsesCache(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	calls := 0
	api := tg.NewClient(dialogInvoker(func(_ context.Context, input bin.Encoder, output bin.Decoder) error {
		req := input.(*tg.MessagesGetDialogsRequest)
		response := output.(*tg.MessagesDialogsBox)
		calls++
		switch calls {
		case 1:
			if _, ok := req.OffsetPeer.(*tg.InputPeerEmpty); !ok || req.OffsetID != 0 {
				t.Fatalf("unexpected initial request: %v", req)
			}
			user := &tg.PeerUser{UserID: 50}
			response.Dialogs = &tg.MessagesDialogsSlice{
				Count: 2, Dialogs: []tg.DialogClass{&tg.Dialog{Peer: user, TopMessage: 8}},
				Messages: []tg.MessageClass{&tg.Message{ID: 8, Date: 10, PeerID: user}},
				Users:    []tg.UserClass{&tg.User{ID: 50, AccessHash: -500}},
			}
		case 2:
			if _, ok := req.OffsetPeer.(*tg.InputPeerUser); !ok || req.OffsetID != 8 || req.OffsetDate != 10 {
				t.Fatalf("unexpected next request: %v", req)
			}
			response.Dialogs = &tg.MessagesDialogs{
				Chats: []tg.ChatClass{&tg.Channel{ID: 60, AccessHash: 600}, &tg.Channel{ID: 61, AccessHash: 610, Min: true}},
			}
		default:
			t.Fatal("cache hit called getDialogs")
		}
		return nil
	}))
	client := &Client{api: api, sender: message.NewSender(api), runtimePeerCache: db}
	if err := client.bindRuntimePeerCache(&tg.User{ID: 10}); err != nil {
		t.Fatal(err)
	}
	channel := tasks.Target{Kind: tasks.PeerChannel, ID: 60}
	for range 2 {
		peer, err := client.resolvePeer(ctx, channel)
		if err != nil || peer == nil || peer.(*tg.InputPeerChannel).AccessHash != 600 {
			t.Fatalf("channel resolution: %v, %v", peer, err)
		}
	}
	peer, err := client.resolvePeer(ctx, tasks.Target{Kind: tasks.PeerUser, ID: 50})
	if err != nil || peer == nil || peer.(*tg.InputPeerUser).AccessHash != -500 || calls != 2 {
		t.Fatalf("user resolution or call count: %v, %v, %d", peer, err, calls)
	}
	if _, err := db.GetPeer(ctx, "10", "channel", 61); err != store.ErrPeerNotFound {
		t.Fatalf("minimal channel cache lookup: %v", err)
	}
	if err := client.bindRuntimePeerCache(&tg.User{ID: 11, Bot: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.resolvePeer(ctx, channel); err == nil || calls != 2 {
		t.Fatal("different bot account reused a hash or called getDialogs")
	}
	if err := savePeerEntities(ctx, db, "11", &tg.UpdatesCombined{
		Chats: []tg.ChatClass{&tg.Channel{ID: 60, AccessHash: 601}},
	}); err != nil {
		t.Fatal(err)
	}
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			peer, err := client.resolvePeer(ctx, channel)
			if err != nil || peer == nil || peer.(*tg.InputPeerChannel).AccessHash != 601 {
				t.Errorf("concurrent bot cache read: %v, %v", peer, err)
			}
		})
	}
	readers.Wait()
}

type expiredPeerCache struct{ PeerCache }

func (expiredPeerCache) GetPeer(_ context.Context, account, kind string, id int64) (store.Peer, error) {
	return store.Peer{AccountID: account, Kind: kind, ID: id, AccessHash: 200,
		UpdatedAt: time.Now().Add(-2 * peerCacheTTL).Unix()}, nil
}

func TestExpiredTelegramPeerIsACacheMiss(t *testing.T) {
	peer, err := loadPeer(context.Background(), expiredPeerCache{}, "10", "user", 20)
	if peer != nil || err != nil {
		t.Fatalf("expired cache entry: %v, %v", peer, err)
	}
}
