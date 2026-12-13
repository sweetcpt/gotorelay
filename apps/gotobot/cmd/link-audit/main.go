// link-audit only reads the two authorized channels; it never opens the live session.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/gotd/td/session"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"gotobot/internal/config"
	"os"
	"path/filepath"
	"sort"
	"time"

	"gotobot/internal/media"
)

type row struct {
	ChatID    int64  `json:"chat_id"`
	Title     string `json:"title"`
	MessageID int    `json:"message_id"`
	Date      string `json:"date"`
	Text      string `json:"text"`
	MediaType string `json:"media_type,omitempty"`
	MIME      string `json:"mime,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Protected bool   `json:"protected"`
}

func main() {
	cfgPath := flag.String("config", "", "existing config (default: GOTORELAY_GOTOBOT_CONFIG, <data>/config/config.yaml, or the legacy path)")
	output := flag.String("output", "link-audit.jsonl", "private JSONL output")
	idsFile := flag.String("ids-file", "", "resend ledger with exact per-channel IDs")
	minimum := flag.Int("min", 1, "first ID without a ledger")
	maximum := flag.Int("max", 2000, "last ID without a ledger")
	channel := flag.String("channel", "both", "both, joylink, or melink")
	flag.Parse()
	if *cfgPath == "" {
		*cfgPath = defaultConfigPath()
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fatal("config read failed")
	}
	wanted := map[int64][]int{4423205712: {}, 4443268501: {}}
	if *channel == "joylink" {
		delete(wanted, 4443268501)
	} else if *channel == "melink" {
		delete(wanted, 4423205712)
	} else if *channel != "both" {
		fatal("unknown channel")
	}
	if *idsFile != "" {
		var ledger struct {
			Messages map[string]struct {
				ChatID int64 `json:"chat_id"`
				IDs    []int `json:"message_ids"`
			} `json:"messages"`
		}
		b, e := media.ReadBoundedFile(*idsFile, media.MaxMetadataFileBytes)
		if e != nil || json.Unmarshal(b, &ledger) != nil {
			fatal("receipt ledger read failed")
		}
		for _, m := range ledger.Messages {
			id := -m.ChatID - 1000000000000
			if _, ok := wanted[id]; ok {
				wanted[id] = append(wanted[id], m.IDs...)
			}
		}
	} else {
		if *minimum < 1 || *maximum < *minimum || *maximum-*minimum > 20000 {
			fatal("invalid ID range")
		}
		for id := range wanted {
			for i := *minimum; i <= *maximum; i++ {
				wanted[id] = append(wanted[id], i)
			}
		}
	}
	f, e := os.OpenFile(*output, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if e != nil {
		fatal("output must be a new writable file")
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	client := gotd.NewClient(cfg.APIID, cfg.APIHash, gotd.Options{SessionStorage: &session.StorageMemory{}, NoUpdates: true})
	err = client.Run(ctx, func(ctx context.Context) error {
		if _, e := client.Auth().Bot(ctx, cfg.Token); e != nil {
			return fmt.Errorf("bot authentication failed: %w", e)
		}
		for _, id := range []int64{4423205712, 4443268501} {
			ids, ok := wanted[id]
			if !ok || len(ids) == 0 {
				continue
			}
			sort.Ints(ids)
			unique := ids[:0]
			for _, v := range ids {
				if len(unique) == 0 || unique[len(unique)-1] != v {
					unique = append(unique, v)
				}
			}
			if e := audit(ctx, client.API(), id, unique, f); e != nil {
				return e
			}
		}
		return f.Sync()
	})
	if err != nil {
		fatal(fmt.Sprintf("read-only audit failed: %v", err))
	}
}
func defaultConfigPath() string {
	if explicit := os.Getenv("GOTORELAY_GOTOBOT_CONFIG"); explicit != "" {
		return explicit
	}
	if root := os.Getenv("GOTORELAY_DATA_DIR"); root != "" {
		return filepath.Join(root, "config", "config.yaml")
	}
	return "/opt/tg-bot-go/config.yaml"
}

func audit(ctx context.Context, api *tg.Client, id int64, ids []int, f *os.File) error {
	channels, e := api.ChannelsGetChannels(ctx, []tg.InputChannelClass{&tg.InputChannel{ChannelID: id}})
	if e != nil {
		return e
	}
	var channel *tg.Channel
	for _, item := range channels.GetChats() {
		if ch, ok := item.(*tg.Channel); ok && ch.ID == id {
			channel = ch
		}
	}
	if channel == nil {
		return fmt.Errorf("channel %d absent", id)
	}
	input := &tg.InputChannel{ChannelID: id, AccessHash: channel.AccessHash}
	count, maxID := 0, 0
	for start := 0; start < len(ids); start += 100 {
		end := start + 100
		if end > len(ids) {
			end = len(ids)
		}
		messages := make([]tg.InputMessageClass, 0, end-start)
		for _, v := range ids[start:end] {
			messages = append(messages, &tg.InputMessageID{ID: v})
		}
		var result tg.MessagesMessagesClass
		for {
			result, e = api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{Channel: input, ID: messages})
			if delay, ok := tgerr.AsFloodWait(e); ok {
				select {
				case <-time.After(delay + time.Second):
					continue
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			break
		}
		if e != nil {
			return e
		}
		modified, ok := result.AsModified()
		if !ok {
			return fmt.Errorf("channel %d unexpected messages response", id)
		}
		for _, v := range modified.GetMessages() {
			m, ok := v.(*tg.Message)
			if !ok {
				continue
			}
			r := row{ChatID: -1000000000000 - id, Title: channel.Title, MessageID: m.ID, Date: time.Unix(int64(m.Date), 0).UTC().Format(time.RFC3339), Text: m.Message, Protected: m.Noforwards}
			switch media := m.Media.(type) {
			case *tg.MessageMediaPhoto:
				r.MediaType = "photo"
			case *tg.MessageMediaDocument:
				r.MediaType = "document"
				if d, ok := media.Document.(*tg.Document); ok {
					r.MIME = d.MimeType
					r.Size = d.Size
				}
			}
			b, e := json.Marshal(r)
			if e != nil {
				return e
			}
			if _, e = f.Write(append(b, '\n')); e != nil {
				return e
			}
			count++
			if m.ID > maxID {
				maxID = m.ID
			}
		}
		if e := f.Sync(); e != nil {
			return e
		}
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	fmt.Printf("channel=%d title=%q requested=%d returned=%d max_id=%d\n", id, channel.Title, len(ids), count, maxID)
	return nil
}
func fatal(s string) { fmt.Fprintln(os.Stderr, s); os.Exit(1) }
