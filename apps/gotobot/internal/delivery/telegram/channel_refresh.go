package telegram

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"gotobot/internal/scheduler/tasks"
)

var errChannelRefreshCooling = errors.New("telegram channel lookup is temporarily cooling down")

func (c *Client) refreshChannelPeer(ctx context.Context, sender *message.Sender, cache PeerCache, account string, target tasks.Target) (tg.InputPeerClass, error) {
	key := fmt.Sprintf("%s:%d:%s", account, target.ID, strings.ToLower(target.Username))
	floodKey := account + ":flood"
	result := c.channelResolution.DoChan(key, func() (any, error) {
		if cached, err := loadPeer(ctx, cache, account, "channel", target.ID); err != nil || cached != nil {
			return cached, err
		}
		now := time.Now()
		c.channelCooldownMu.Lock()
		cooling := now.Before(c.channelCooldown[key]) || now.Before(c.channelCooldown[floodKey])
		c.channelCooldownMu.Unlock()
		if cooling {
			return nil, errChannelRefreshCooling
		}
		peer, err := sender.ResolveDomain(target.Username).AsInputPeer(ctx)
		if err == nil {
			channel, ok := peer.(*tg.InputPeerChannel)
			if !ok || channel.ChannelID != target.ID || channel.AccessHash == 0 {
				err = errors.New("telegram channel username resolved to a different or incomplete peer")
			} else if err = rememberChannel(ctx, cache, account, channel, target.Username); err == nil {
				return channel, nil
			}
		}
		now = time.Now()
		cooldown := time.Minute
		cooldownKey := key
		if wait, ok := tgerr.AsFloodWait(err); ok {
			cooldown = max(cooldown, wait+time.Second)
			cooldownKey = floodKey
		}
		c.channelCooldownMu.Lock()
		if c.channelCooldown == nil {
			c.channelCooldown = make(map[string]time.Time)
		}
		for k, end := range c.channelCooldown {
			if !end.After(now) {
				delete(c.channelCooldown, k)
			}
		}
		c.channelCooldown[cooldownKey] = maxTime(c.channelCooldown[cooldownKey], now.Add(cooldown))
		c.channelCooldownMu.Unlock()
		return nil, err
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case resolved := <-result:
		if resolved.Err != nil {
			return nil, resolved.Err
		}
		return resolved.Val.(tg.InputPeerClass), nil
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
