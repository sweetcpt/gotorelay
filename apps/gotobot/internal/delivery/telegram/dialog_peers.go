package telegram

import (
	"context"
	"fmt"
	"time"

	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"
	"gotobot/internal/store"
)

const peerCacheTTL = 24 * time.Hour

// peerEntities is satisfied by full MTProto update envelopes and dialog pages.
type peerEntities interface {
	GetUsers() []tg.UserClass
	GetChats() []tg.ChatClass
}

func savePeerEntities(ctx context.Context, cache PeerCache, account string, entities peerEntities) error {
	for _, entity := range entities.GetUsers() {
		user, ok := entity.(*tg.User)
		if !ok || user.Min || user.Deleted || user.Self || user.ID <= 0 || user.AccessHash == 0 {
			continue
		}
		if err := cache.PutPeer(ctx, store.Peer{AccountID: account, Kind: "user", ID: user.ID, AccessHash: user.AccessHash, Username: user.Username}); err != nil {
			return err
		}
	}
	for _, entity := range entities.GetChats() {
		channel, ok := entity.(*tg.Channel)
		if !ok || channel.Min || channel.ID <= 0 || channel.AccessHash == 0 {
			continue
		}
		if err := cache.PutPeer(ctx, store.Peer{AccountID: account, Kind: "channel", ID: channel.ID, AccessHash: channel.AccessHash, Username: channel.Username, Title: channel.Title}); err != nil {
			return err
		}
	}
	return nil
}

func discoverDialogPeers(ctx context.Context, api *tg.Client, cache PeerCache, account string, kind string, id int64) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var found bool
	iter := dialogs.NewIterator(dialogs.QueryFunc(func(ctx context.Context, req dialogs.Request) (tg.MessagesDialogsClass, error) {
		result, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
			Limit: req.Limit, OffsetPeer: req.OffsetPeer, OffsetID: req.OffsetID, OffsetDate: req.OffsetDate,
		})
		if err != nil {
			return nil, err
		}
		if entities, ok := result.(peerEntities); ok {
			if err := savePeerEntities(ctx, cache, account, entities); err != nil {
				return nil, err
			}
			peer, err := loadPeer(ctx, cache, account, kind, id)
			if err != nil {
				return nil, err
			}
			found = peer != nil
		}
		return result, nil
	}), 100)
	for !found && iter.Next(ctx) {
	}
	if !found && iter.Err() != nil {
		return fmt.Errorf("discover Telegram dialog peers: %w", iter.Err())
	}
	return nil
}
