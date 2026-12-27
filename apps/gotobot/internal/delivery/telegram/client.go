package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gotd/td/session"
	gotdtelegram "github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/telegram/message/entity"
	gotdhtml "github.com/gotd/td/telegram/message/html"
	"github.com/gotd/td/telegram/message/styling"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"golang.org/x/net/proxy"
	"golang.org/x/sync/singleflight"

	"gotobot/internal/config"
	"gotobot/internal/delivery"
	"gotobot/internal/media"
	"gotobot/internal/media/processrun"
	"gotobot/internal/scheduler/tasks"
	"gotobot/internal/store"
)

type Client struct {
	cfg     config.Config
	handler *Handler

	mu                   sync.RWMutex
	sender               *message.Sender
	api                  *tg.Client
	peerCache            PeerCache
	selfID               atomic.Int64
	peerAccountID        string
	peerAccountBot       bool
	runtimePeerCache     PeerCache
	channelResolution    singleflight.Group
	channelCooldownMu    sync.Mutex
	channelCooldown      map[string]time.Time
	channelLastSend      map[string]time.Time
	streamMu             sync.Mutex
	streamMsgs           map[string]streamMsgState
	progressEditInterval time.Duration
}

const defaultProgressEditInterval = 2 * time.Second

const defaultChannelSendInterval = 2 * time.Second

func (c *Client) paceTarget(ctx context.Context, target tasks.Target) error {
	key := fmt.Sprintf("%s:%d:%s", target.Kind, target.ID, strings.ToLower(strings.TrimSpace(target.Username)))
	if target.Kind == "" && target.ID == 0 && strings.TrimSpace(target.Username) == "" {
		return nil
	}
	c.channelCooldownMu.Lock()
	if c.channelLastSend == nil {
		c.channelLastSend = make(map[string]time.Time)
	}
	now := time.Now()
	next := now
	if last, ok := c.channelLastSend[key]; ok {
		if earliest := last.Add(defaultChannelSendInterval); earliest.After(now) {
			next = earliest
		}
	}
	c.channelLastSend[key] = next
	wait := next.Sub(now)
	c.channelCooldownMu.Unlock()
	if wait > 0 {
		return sleepCtx(ctx, wait)
	}
	return nil
}

func NewClient(cfg config.Config, handler *Handler) *Client {
	return &Client{cfg: cfg, handler: handler}
}

func (c *Client) Run(ctx context.Context) error {
	if strings.TrimSpace(c.cfg.Token) == "" {
		return errors.New("telegram bot token is required")
	}
	if c.cfg.APIID <= 0 || strings.TrimSpace(c.cfg.APIHash) == "" {
		return errors.New("telegram api_id/api_hash are required for MTProto mode")
	}

	dispatcher := tg.NewUpdateDispatcher()
	var updateAccount atomic.Pointer[string]
	dispatcher.OnNewMessage(func(ctx context.Context, entities tg.Entities, update *tg.UpdateNewMessage) error {
		return c.handleNewMessage(ctx, entities, update)
	})

	opts := gotdtelegram.Options{
		SessionStorage: &session.FileStorage{Path: c.cfg.SessionFile},
		UpdateHandler: gotdtelegram.UpdateHandlerFunc(func(ctx context.Context, update tg.UpdatesClass) error {
			account := updateAccount.Load()
			if entities, ok := update.(peerEntities); ok && account != nil {
				if err := savePeerEntities(ctx, c.runtimePeerCache, *account, entities); err != nil && ctx.Err() == nil {
					log.Print("[Telegram] failed to persist update peer entities")
				}
			}
			return dispatcher.Handle(ctx, update)
		}),
		// A burst of channel sends earns a few seconds of FLOOD_WAIT. Without
		// this the RPC error reaches the delivery path, which treats it as a
		// permanent failure and drops the task.
		Middlewares: []gotdtelegram.Middleware{
			newFloodWaitMiddleware(c.cfg.FloodWaitRetries, c.cfg.FloodWaitMaxDelay),
		},
	}

	if proxyURL := c.resolveProxy(); proxyURL != "" {
		log.Printf("[Telegram] using SOCKS5 proxy: %s", safeProxyLabel(proxyURL))
		pd, err := proxyFromURL(proxyURL)
		if err != nil {
			return fmt.Errorf("parse proxy configuration: %w", err)
		}
		opts.Resolver = dcs.Plain(dcs.PlainOptions{
			Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
				type result struct {
					conn net.Conn
					err  error
				}
				ch := make(chan result, 1)
				go func() {
					c, e := pd.Dial(network, addr)
					ch <- result{c, e}
				}()
				select {
				case r := <-ch:
					return r.conn, r.err
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		})
	}

	client := gotdtelegram.NewClient(c.cfg.APIID, c.cfg.APIHash, opts)
	return client.Run(ctx, func(ctx context.Context) error {
		status, err := client.Auth().Status(ctx)
		if err != nil {
			return err
		}
		if !status.Authorized {
			if _, err := client.Auth().Bot(ctx, c.cfg.Token); err != nil {
				return err
			}
		}

		// Bind persisted access hashes to the authenticated identity, not
		// a config filename, token, or an unauthenticated session hint.
		self, selfErr := client.Self(ctx)
		if selfErr == nil && self != nil {
			c.selfID.Store(self.ID)
			defer c.selfID.Store(0)
		}
		if c.runtimePeerCache != nil {
			err := selfErr
			if err != nil {
				return fmt.Errorf("resolve authenticated Telegram account: %w", err)
			}
			if err := c.bindRuntimePeerCache(self); err != nil {
				return err
			}
			account := strconv.FormatInt(self.ID, 10)
			updateAccount.Store(&account)
			defer updateAccount.Store(nil)
		}
		c.mu.Lock()
		c.api = client.API()
		c.sender = message.NewSender(c.api)
		c.mu.Unlock()
		defer func() {
			c.mu.Lock()
			c.sender = nil
			c.api = nil
			if c.runtimePeerCache != nil {
				c.peerCache = nil
				c.peerAccountID = ""
			}
			c.mu.Unlock()
		}()

		return gotdtelegram.RunUntilCanceled(ctx, client)
	})
}

func (c *Client) ResolveUsername(ctx context.Context, username string) (tasks.Target, error) {
	username = strings.TrimSpace(strings.TrimPrefix(username, "@"))
	if username == "" {
		return tasks.Target{}, errors.New("username is empty")
	}

	sender := c.currentSender()
	if sender == nil {
		return tasks.Target{}, errors.New("telegram sender is not ready")
	}
	peer, err := sender.ResolveDomain(username).AsInputPeer(ctx)
	if err != nil {
		return tasks.Target{}, err
	}
	// Callers (/allow, /deny) need a concrete user ID; a Target with ID 0 is
	// rejected downstream, so resolving without filling it is useless.
	user, ok := peer.(*tg.InputPeerUser)
	if !ok {
		return tasks.Target{}, fmt.Errorf("@%s 不是用户账号，无法加入白名单", username)
	}
	return tasks.Target{
		Kind:       tasks.PeerUser,
		ID:         user.UserID,
		AccessHash: user.AccessHash,
		Username:   username,
	}, nil
}

func (c *Client) SendText(ctx context.Context, target tasks.Target, text string) error {
	if key := streamProgressKey(text); key != "" {
		return c.SendOrEditProgress(ctx, target, key, text)
	}
	err := c.SendMTProtoText(ctx, target, text)
	if !errors.Is(err, errPeerUnresolved) {
		return err
	}
	c.mu.RLock()
	account, bot := c.peerAccountID, c.peerAccountBot
	c.mu.RUnlock()
	token := strings.TrimSpace(c.cfg.Token)
	chatID, ok := botNotificationChatID(target, token, account, bot)
	if !ok {
		return err
	}
	if err := sendBotNotification(ctx, botNotificationHTTP, token, chatID, text); err != nil {
		return err
	}
	log.Print("[Telegram] Bot API channel notification received a matching message receipt")
	return nil
}

// SendArchiveCard sends the completion card with an inline keyboard through
// the Bot API when the requesting chat is addressable by the bot. Otherwise it
// falls back to the normal sender with a plain-text version of the links.
func (c *Client) SendArchiveCard(ctx context.Context, target tasks.Target, card ArchiveCard) error {
	token := strings.TrimSpace(c.cfg.Token)
	if token != "" {
		if chatID, ok := archiveCardChatID(target); ok {
			if err := sendBotArchiveCard(ctx, botNotificationHTTP, token, chatID, card); err == nil {
				return nil
			}
		}
	}
	return c.SendText(ctx, target, card.PlainText)
}

func (c *Client) SendProgress(ctx context.Context, target tasks.Target, text string) error {
	if key := streamProgressKey(text); key != "" {
		return c.SendOrEditProgress(ctx, target, key, text)
	}
	return c.SendMTProtoText(ctx, target, text)
}

// SendOrEditProgress keeps a single streaming status message per (chat, key)
// and edits it in place with throttling so status updates do not spam chats
// or trigger Telegram FLOOD_WAIT limits.
func (c *Client) SendOrEditProgress(ctx context.Context, target tasks.Target, key, text string) error {
	c.mu.RLock()
	sender, api := c.sender, c.api
	c.mu.RUnlock()
	if sender == nil || api == nil {
		return ErrSenderNotReady
	}
	mapKey := fmt.Sprintf("%s:%d:%s|%s", target.Kind, target.ID, strings.ToLower(strings.TrimSpace(target.Username)), key)
	transport, err := c.progressTransport(ctx, target)
	if err != nil {
		return textNotSent{cause: err}
	}
	return c.runProgress(ctx, transport, mapKey, text, time.Now())
}

func (c *Client) progressTransport(ctx context.Context, target tasks.Target) (progressTransport, error) {
	peer, err := c.resolvePeer(ctx, target)
	if err == nil {
		if target.IsSelf {
			peer = &tg.InputPeerSelf{}
		}
		return &mtprotoProgressTransport{client: c, target: target, peer: peer}, nil
	}
	if errors.Is(err, errPeerUnresolved) {
		c.mu.RLock()
		account, bot := c.peerAccountID, c.peerAccountBot
		c.mu.RUnlock()
		token := strings.TrimSpace(c.cfg.Token)
		if chatID, ok := botNotificationChatID(target, token, account, bot); ok {
			return &botProgressTransport{client: c, token: token, chatID: chatID}, nil
		}
	}
	return nil, err
}

type mtprotoProgressTransport struct {
	client *Client
	target tasks.Target
	peer   tg.InputPeerClass
}

func (t *mtprotoProgressTransport) editProgressMessage(ctx context.Context, msgID int, text string) (bool, error) {
	api := t.client.currentAPI()
	if api == nil {
		return false, ErrSenderNotReady
	}
	plain, entities := buildStyledContent(text)
	request := &tg.MessagesEditMessageRequest{Peer: t.peer, ID: msgID}
	request.SetMessage(plain)
	if len(entities) > 0 {
		request.SetEntities(entities)
	}
	_, err := api.MessagesEditMessage(ctx, request)
	if err != nil {
		if rpcErr, ok := tgerr.As(err); ok && rpcErr.IsOneOf("MESSAGE_NOT_MODIFIED") {
			return true, nil
		}
		return false, err
	}
	return false, nil
}

func (t *mtprotoProgressTransport) sendProgressMessage(ctx context.Context, text string) (int, error) {
	sender := t.client.currentSender()
	if sender == nil {
		return 0, ErrSenderNotReady
	}
	builder := sender.To(t.peer)
	if t.target.IsSelf {
		builder = sender.Self()
	}
	updates, err := builder.StyledText(ctx, styledTextOptions(text)...)
	if err != nil {
		return 0, ClassifyPublishError(err)
	}
	return extractSentMessageID(updates), nil
}

type botProgressTransport struct {
	client *Client
	token  string
	chatID int64
}

func (t *botProgressTransport) editProgressMessage(ctx context.Context, msgID int, text string) (bool, error) {
	return editBotNotification(ctx, botNotificationHTTP, t.token, t.chatID, int64(msgID), text)
}

func (t *botProgressTransport) sendProgressMessage(ctx context.Context, text string) (int, error) {
	msgID, err := sendBotNotificationMessage(ctx, botNotificationHTTP, t.token, t.chatID, text)
	if err != nil {
		return 0, err
	}
	log.Print("[Telegram] Bot API channel notification received a matching message receipt")
	return int(msgID), nil
}

func extractSentMessageID(updates tg.UpdatesClass) int {
	switch u := updates.(type) {
	case *tg.UpdateShortSentMessage:
		return u.ID
	case *tg.UpdateShortMessage:
		return u.ID
	case *tg.UpdateShortChatMessage:
		return u.ID
	case *tg.UpdateShort:
		return extractUpdateMessageID(u.Update)
	case *tg.Updates:
		return extractUpdatesMessageID(u.Updates)
	case *tg.UpdatesCombined:
		return extractUpdatesMessageID(u.Updates)
	}
	return 0
}

func extractUpdatesMessageID(updates []tg.UpdateClass) int {
	pending := 0
	for _, upd := range updates {
		if id := extractUpdateMessageID(upd); id > 0 {
			if _, isMessageID := upd.(*tg.UpdateMessageID); isMessageID && pending == 0 {
				pending = id
				continue
			}
			return id
		}
	}
	return pending
}

func extractUpdateMessageID(upd tg.UpdateClass) int {
	switch m := upd.(type) {
	case *tg.UpdateMessageID:
		return m.ID
	case *tg.UpdateNewMessage:
		if msg, ok := m.Message.(*tg.Message); ok {
			return msg.ID
		}
	case *tg.UpdateNewChannelMessage:
		if msg, ok := m.Message.(*tg.Message); ok {
			return msg.ID
		}
	case *tg.UpdateNewScheduledMessage:
		if msg, ok := m.Message.(*tg.Message); ok {
			return msg.ID
		}
	}
	return 0
}

func (c *Client) uploadFile(ctx context.Context, api uploader.Client, path string) (tg.InputFileClass, error) {
	return delivery.UploadTelegramFile(ctx, api, path)
}

func (c *Client) SendStandardMedia(ctx context.Context, target tasks.Target, path string, protectContent bool) error {
	c.mu.RLock()
	sender := c.sender
	api := c.api
	c.mu.RUnlock()

	if sender == nil || api == nil {
		return errors.New("telegram client is not ready")
	}
	peer, err := c.resolvePeer(ctx, target)
	if err != nil {
		return err
	}

	f, err := c.uploadFile(ctx, api, path)
	if err != nil {
		return err
	}

	var m message.MediaOption
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".mp4", ".mkv", ".mov", ".webm":
		doc := message.UploadedDocument(f).Filename(filepath.Base(path))
		if ext == ".mp4" || ext == ".mov" {
			doc = doc.MIME("video/mp4")
		}
		if thumbPath, thumbCleanup, thumbErr := c.extractVideoThumb(ctx, path); thumbErr == nil {
			defer thumbCleanup()
			if thumbInput, uploadErr := c.uploadFile(ctx, api, thumbPath); uploadErr == nil {
				doc = doc.Thumb(thumbInput)
			}
		}
		vb := doc.Video()
		if w, h, dur, err := c.probeVideoInfo(path); err == nil {
			vb = vb.Resolution(w, h).Duration(time.Duration(dur * float64(time.Second)))
			log.Printf("[Video] %s: %dx%d, %.1fs", filepath.Base(path), w, h, dur)
		}
		m = vb.SupportsStreaming()
	case ".jpg", ".jpeg", ".png", ".webp":
		m = message.UploadedPhoto(f)
	case ".mp3", ".m4a", ".ogg", ".wav":
		m = message.Audio(f)
	case ".gif":
		m = message.GIF(f)
	default:
		m = message.File(f).Filename(filepath.Base(path))
	}

	if err := c.paceTarget(ctx, target); err != nil {
		return err
	}
	rb := sender.To(peer)
	if protectContent {
		_, err = rb.NoForwards().Media(ctx, m)
	} else {
		_, err = rb.Media(ctx, m)
	}
	return ClassifyPublishError(err)
}

func isReplayImagePath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg", ".png", ".webp":
		return true
	default:
		return false
	}
}

// prepareReplayMedia only applies the bounded photo preview pipeline to image
// files. Videos and other media types must bypass it and keep the normal
// Telegram video/document delivery path regardless of their size.
func prepareReplayMedia(ctx context.Context, ffmpegPath, path string) (string, func(), bool, error) {
	if !isReplayImagePath(path) {
		return path, func() {}, false, nil
	}
	mediaPath, cleanup, err := media.PrepareReplayPhoto(ctx, ffmpegPath, path, 0, 0)
	if err != nil {
		return "", func() {}, false, err
	}
	return mediaPath, cleanup, mediaPath != path, nil
}

// looksLikeHTMLCaption reports whether a caption carries the shared social HTML
// markup (an inline link or an expandable blockquote). Plain status/progress
// captions never contain these and keep the plain styling path.
func looksLikeHTMLCaption(caption string) bool {
	return strings.Contains(caption, "<blockquote") || strings.Contains(caption, "<a href=")
}

// captionTextOptions renders a social HTML caption into Telegram entities via
// gotd's Bot-API HTML parser, or falls back to plain text for ordinary captions.
func captionTextOptions(caption string) []styling.StyledTextOption {
	if strings.TrimSpace(caption) == "" {
		return nil
	}
	if looksLikeHTMLCaption(caption) {
		return []styling.StyledTextOption{styling.Custom(func(eb *entity.Builder) error {
			return gotdhtml.HTML(strings.NewReader(caption), eb, gotdhtml.Options{})
		})}
	}
	return []styling.StyledTextOption{styling.Plain(caption)}
}

// styledCaptionContent renders a caption string (HTML or plain) into a plain
// message body and Telegram entities for low-level send requests.
func styledCaptionContent(caption string) (string, []tg.MessageEntityClass, error) {
	opts := captionTextOptions(caption)
	if len(opts) == 0 {
		return "", nil, nil
	}
	tb := entity.Builder{}
	if err := styling.Perform(&tb, opts...); err != nil {
		return "", nil, err
	}
	plain, entities := tb.Complete()
	return plain, entities, nil
}

// SendReaction adds or replaces this account's reaction on a message. Callers
// treat failures as non-fatal (cosmetic progress feedback only).
func (c *Client) SendReaction(ctx context.Context, target tasks.Target, msgID int, emoji string) error {
	peer, err := c.resolvePeer(ctx, target)
	if err != nil {
		return err
	}
	api := c.currentAPI()
	if api == nil {
		return ErrSenderNotReady
	}
	_, err = api.MessagesSendReaction(ctx, &tg.MessagesSendReactionRequest{
		Peer:     peer,
		MsgID:    msgID,
		Reaction: []tg.ReactionClass{&tg.ReactionEmoji{Emoticon: emoji}},
	})
	return ClassifyPublishError(err)
}

// newSingleMediaRequest builds a photo/video send request with the caption shown
// above the media (InvertMedia / show_caption_above_media).
func newSingleMediaRequest(peer tg.InputPeerClass, media tg.InputMediaClass, caption string, protectContent bool) (*tg.MessagesSendMediaRequest, error) {
	plain, entities, err := styledCaptionContent(caption)
	if err != nil {
		return nil, err
	}
	request := &tg.MessagesSendMediaRequest{
		Peer:     peer,
		Media:    media,
		Message:  plain,
		Entities: entities,
		RandomID: time.Now().UnixNano(),
	}
	request.InvertMedia = true
	if protectContent {
		request.Noforwards = true
	}
	return request, nil
}

// sendMediaWithCaption sends one uploaded photo/video with the caption shown
// above the media; documents and archives never use this path.
func (c *Client) sendMediaWithCaption(ctx context.Context, target tasks.Target, peer tg.InputPeerClass, media tg.InputMediaClass, caption string, protectContent bool) error {
	request, err := newSingleMediaRequest(peer, media, caption, protectContent)
	if err != nil {
		return err
	}
	if err := c.paceTarget(ctx, target); err != nil {
		return err
	}
	api := c.currentAPI()
	if api == nil {
		return ErrSenderNotReady
	}
	_, err = api.MessagesSendMedia(ctx, request)
	return ClassifyPublishError(err)
}

// SendReplayMedia keeps supported images and videos as Telegram media so the
// client can render a preview, while still attaching the replay caption. Photo
// and video captions are shown above the media (InvertMedia) by default.
func (c *Client) SendReplayMedia(ctx context.Context, target tasks.Target, path, caption string, protectContent bool) error {
	c.mu.RLock()
	sender := c.sender
	api := c.api
	c.mu.RUnlock()

	if sender == nil || api == nil {
		return errors.New("telegram client is not ready")
	}
	mediaPath, cleanup, previewed, err := prepareReplayMedia(ctx, c.cfg.FFmpegPath, path)
	if err != nil {
		return err
	}
	defer cleanup()
	if previewed {
		log.Printf("[Telegram] replay image %s exceeds photo limit; sending a bounded preview", filepath.Base(path))
	}
	peer, err := c.resolvePeer(ctx, target)
	if err != nil {
		return err
	}
	f, err := c.uploadFile(ctx, api, mediaPath)
	if err != nil {
		return err
	}

	ext := strings.ToLower(filepath.Ext(mediaPath))
	switch ext {
	case ".jpg", ".jpeg", ".png", ".webp":
		return c.sendMediaWithCaption(ctx, target, peer, &tg.InputMediaUploadedPhoto{File: f}, caption, protectContent)
	case ".mp4", ".mkv", ".mov", ".webm":
		media := &tg.InputMediaUploadedDocument{
			File:     f,
			MimeType: "video/mp4",
			Attributes: []tg.DocumentAttributeClass{
				&tg.DocumentAttributeFilename{FileName: filepath.Base(path)},
			},
		}
		videoAttr := &tg.DocumentAttributeVideo{SupportsStreaming: true}
		if w, h, dur, probeErr := c.probeVideoInfo(path); probeErr == nil {
			videoAttr.W, videoAttr.H, videoAttr.Duration = w, h, dur
		}
		media.Attributes = append(media.Attributes, videoAttr)
		if thumbPath, thumbCleanup, thumbErr := c.extractVideoThumb(ctx, path); thumbErr == nil {
			defer thumbCleanup()
			if thumbInput, uploadErr := c.uploadFile(ctx, api, thumbPath); uploadErr == nil {
				media.Thumb = thumbInput
			}
		}
		return c.sendMediaWithCaption(ctx, target, peer, media, caption, protectContent)
	}

	// Non photo/video media keeps the previewable builder path (no inversion).
	captionOptions := captionTextOptions(caption)
	var media message.MediaOption
	switch ext {
	case ".mp3", ".m4a", ".ogg", ".wav":
		media = message.Audio(f, captionOptions...)
	case ".gif":
		media = message.GIF(f, captionOptions...)
	default:
		media = message.File(f, captionOptions...).Filename(filepath.Base(path))
	}
	if err := c.paceTarget(ctx, target); err != nil {
		return err
	}
	senderToPeer := sender.To(peer)
	if protectContent {
		_, err = senderToPeer.NoForwards().Media(ctx, media)
	} else {
		_, err = senderToPeer.Media(ctx, media)
	}
	return ClassifyPublishError(err)
}

func (c *Client) SendDocument(ctx context.Context, target tasks.Target, path string, protectContent bool) error {
	return c.sendDocument(ctx, target, path, "", protectContent)
}

// SendReplayDocument sends a replay attachment as a forced file so Telegram
// keeps the original bytes instead of applying photo or video compression.
func (c *Client) SendReplayDocument(ctx context.Context, target tasks.Target, path, caption string, protectContent bool) error {
	return c.sendDocument(ctx, target, path, caption, protectContent)
}

func (c *Client) sendDocument(ctx context.Context, target tasks.Target, path, caption string, protectContent bool) error {
	c.mu.RLock()
	sender := c.sender
	api := c.api
	c.mu.RUnlock()

	if sender == nil || api == nil {
		return errors.New("telegram client is not ready")
	}
	peer, err := c.resolvePeer(ctx, target)
	if err != nil {
		return err
	}

	f, err := c.uploadFile(ctx, api, path)
	if err != nil {
		return err
	}

	var m = message.File(f)
	if opts := captionTextOptions(caption); len(opts) > 0 {
		m = message.File(f, opts...)
	}
	if err := c.paceTarget(ctx, target); err != nil {
		return err
	}
	m.Filename(filepath.Base(path))
	rb := sender.To(peer)
	if protectContent {
		_, err = rb.NoForwards().Media(ctx, m)
	} else {
		_, err = rb.Media(ctx, m)
	}
	return ClassifyPublishError(err)
}

func (c *Client) SendMediaGroup(ctx context.Context, target tasks.Target, paths []string, protectContent bool) error {
	return c.sendMediaGroup(ctx, target, paths, "", protectContent)
}

// SendMediaGroupWithCaption attaches the post text to the first media item so
// Telegram presents the text and photo album as one message.
func (c *Client) SendMediaGroupWithCaption(ctx context.Context, target tasks.Target, paths []string, caption string, protectContent bool) error {
	return c.sendMediaGroup(ctx, target, paths, caption, protectContent)
}

func (c *Client) sendMediaGroup(ctx context.Context, target tasks.Target, paths []string, caption string, protectContent bool) error {
	c.mu.RLock()
	api := c.api
	c.mu.RUnlock()

	if api == nil {
		return errors.New("telegram sender is not ready")
	}
	peer, err := c.resolvePeer(ctx, target)
	if err != nil {
		return err
	}
	medias := make([]tg.InputMediaClass, 0, len(paths))
	for _, p := range paths {
		f, err := c.uploadFile(ctx, api, p)
		if err != nil {
			return fmt.Errorf("upload %s: %w", p, err)
		}
		medias = append(medias, buildAlbumInputMedia(f, p))
	}
	request, err := buildAlbumRequest(peer, medias, caption, protectContent, time.Now().UnixNano())
	if err != nil {
		return err
	}
	if len(request.MultiMedia) == 0 {
		return nil
	}
	if err := c.paceTarget(ctx, target); err != nil {
		return err
	}
	_, err = api.MessagesSendMultiMedia(ctx, request)
	if err != nil && isAlbumCompatibilityError(err) {
		return NewRecoverableAlbumError(err)
	}
	return ClassifyPublishError(err)
}

// buildAlbumRequest builds a multi-media (album) request whose group caption is
// shown above the album (InvertMedia/show_caption_above_media) on the first item.
func buildAlbumRequest(peer tg.InputPeerClass, medias []tg.InputMediaClass, caption string, protectContent bool, baseID int64) (*tg.MessagesSendMultiMediaRequest, error) {
	plain, entities, err := styledCaptionContent(caption)
	if err != nil {
		return nil, err
	}
	multi := make([]tg.InputSingleMedia, 0, len(medias))
	for index, media := range medias {
		item := tg.InputSingleMedia{Media: media, RandomID: baseID + int64(index)}
		if index == 0 {
			item.Message = plain
			item.Entities = entities
		}
		multi = append(multi, item)
	}
	request := &tg.MessagesSendMultiMediaRequest{Peer: peer, MultiMedia: multi}
	request.InvertMedia = true
	if protectContent {
		request.Noforwards = true
	}
	return request, nil
}

// buildAlbumInputMedia builds the low-level album item for a path. Photo and
// video stay inline media so the group caption inverts above the album.
func buildAlbumInputMedia(f tg.InputFileClass, path string) tg.InputMediaClass {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".jpg", ".jpeg", ".png", ".webp":
		return &tg.InputMediaUploadedPhoto{File: f}
	case ".mp4", ".mkv", ".mov", ".webm":
		return &tg.InputMediaUploadedDocument{
			File:     f,
			MimeType: "video/mp4",
			Attributes: []tg.DocumentAttributeClass{
				&tg.DocumentAttributeFilename{FileName: filepath.Base(path)},
				&tg.DocumentAttributeVideo{SupportsStreaming: true},
			},
		}
	default:
		return &tg.InputMediaUploadedDocument{
			File:       f,
			ForceFile:  true,
			Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: filepath.Base(path)}},
		}
	}
}

// RecoverableAlbumError marks an error from the final Telegram album RPC for
// a one-time worker fallback to the original individual media sends.
type RecoverableAlbumError struct{ err error }

func (e *RecoverableAlbumError) Error() string { return e.err.Error() }

func (e *RecoverableAlbumError) Unwrap() error { return e.err }

func NewRecoverableAlbumError(err error) error {
	if err == nil {
		return nil
	}
	return &RecoverableAlbumError{err: err}
}

func IsRecoverableAlbumError(err error) bool {
	var recoverable *RecoverableAlbumError
	return errors.As(err, &recoverable)
}

func isAlbumCompatibilityError(err error) bool {
	rpcErr, ok := tgerr.As(err)
	return ok && rpcErr.Code == 400 && rpcErr.IsOneOf("MEDIA_EMPTY", "MEDIA_INVALID")
}

func (c *Client) SendExternalURL(ctx context.Context, target tasks.Target, url string, protectContent bool) error {
	sender := c.currentSender()
	if sender == nil {
		return errors.New("telegram sender is not ready")
	}
	peer, err := c.resolvePeer(ctx, target)
	if err != nil {
		return err
	}

	if protectContent {
		_, err = sender.To(peer).NoForwards().Media(ctx, message.DocumentExternal(url))
	} else {
		_, err = sender.To(peer).Media(ctx, message.DocumentExternal(url))
	}
	return ClassifyPublishError(err)
}

func shouldIgnoreIncomingMessage(msg *tg.Message, from tasks.Target, selfID int64) bool {
	return msg == nil || msg.Out || (selfID > 0 && from.ID == selfID)
}

func (c *Client) handleNewMessage(ctx context.Context, entities tg.Entities, update *tg.UpdateNewMessage) error {
	msg, ok := update.Message.(*tg.Message)
	if !ok {
		return nil
	}

	from := targetFromMessageSender(entities, msg)
	if shouldIgnoreIncomingMessage(msg, from, c.selfID.Load()) {
		return nil
	}
	incoming := IncomingMessage{
		ID:   msg.ID,
		Text: strings.TrimSpace(msg.Message),
		Chat: targetFromPeer(entities, msg.PeerID),
		From: from,
	}
	if reply, ok := replyTargetFromMessage(msg, entities); ok {
		incoming.Reply = &reply
	}
	if incoming.Chat.Empty() || incoming.From.Empty() {
		return nil
	}

	reply, err := c.handler.HandleMessage(ctx, incoming)
	if err != nil {
		_ = c.replyText(ctx, entities, update, "处理失败: "+err.Error())
		return err
	}
	if strings.TrimSpace(reply) == "" {
		return nil
	}
	if streamProgressKey(reply) != "" {
		if err := c.SendProgress(ctx, incoming.Chat, reply); err != nil {
			log.Printf("[Telegram] send streaming status card failed, falling back to plain reply: %v", err)
			return c.replyText(ctx, entities, update, stripCodeTags(reply))
		}
		return nil
	}
	return c.replyText(ctx, entities, update, stripCodeTags(reply))
}

func (c *Client) replyText(ctx context.Context, entities tg.Entities, update *tg.UpdateNewMessage, text string) error {
	sender := c.currentSender()
	if sender == nil {
		return errors.New("telegram sender is not ready")
	}
	_, err := sender.Reply(entities, update).Text(ctx, stripCodeTags(text))
	return err
}

// SendMTProtoText verifies that the destination is usable through MTProto.
func (c *Client) SendMTProtoText(ctx context.Context, target tasks.Target, text string) error {
	sender := c.currentSender()
	if sender == nil {
		return ErrSenderNotReady
	}
	peer, err := c.resolvePeer(ctx, target)
	if err != nil {
		return textNotSent{cause: err}
	}

	builder := sender.To(peer)
	if target.IsSelf {
		builder = sender.Self()
	}
	opts := styledTextOptions(text)
	if looksLikeHTMLCaption(text) {
		opts = captionTextOptions(text)
	}
	_, err = builder.StyledText(ctx, opts...)
	return ClassifyPublishError(err)
}

func targetFromMessageSender(entities tg.Entities, msg *tg.Message) tasks.Target {
	if msg == nil {
		return tasks.Target{}
	}
	if from := targetFromPeer(entities, msg.FromID); !from.Empty() && from.ID != 0 {
		return from
	}

	// Bot PMs may omit FromID; in that case the dialog peer is the sender.
	if peer, ok := msg.PeerID.(*tg.PeerUser); ok {
		if from := targetFromPeer(entities, peer); !from.Empty() {
			return from
		}
		return tasks.Target{Kind: tasks.PeerUser, ID: peer.UserID}
	}

	return targetFromPeer(entities, msg.FromID)
}

func (c *Client) resolvePeer(ctx context.Context, target tasks.Target) (tg.InputPeerClass, error) {
	c.mu.RLock()
	sender, api := c.sender, c.api
	cache, account, bot := c.peerCache, c.peerAccountID, c.peerAccountBot
	c.mu.RUnlock()
	if sender == nil {
		return nil, errors.New("telegram sender is not ready")
	}
	if target.IsSelf {
		return &tg.InputPeerSelf{}, nil
	}

	switch target.Kind {
	case tasks.PeerUser:
		if target.AccessHash != 0 {
			return &tg.InputPeerUser{UserID: target.ID, AccessHash: target.AccessHash}, nil
		}
	case tasks.PeerChat:
		if target.ID != 0 {
			return &tg.InputPeerChat{ChatID: target.ID}, nil
		}
	case tasks.PeerChannel:
		if target.ID != 0 && target.AccessHash != 0 {
			return &tg.InputPeerChannel{ChannelID: target.ID, AccessHash: target.AccessHash}, nil
		}
	}
	if target.ID > 0 && (target.Kind == tasks.PeerUser || target.Kind == tasks.PeerChannel) {
		kind := string(target.Kind)
		cached, err := loadPeer(ctx, cache, account, kind, target.ID)
		if err != nil || cached != nil {
			return cached, err
		}
		if target.Kind == tasks.PeerChannel && target.Username == "" && bot && cache != nil {
			previous, err := cache.GetPeer(ctx, account, kind, target.ID)
			if err != nil && !errors.Is(err, store.ErrPeerNotFound) {
				return nil, err
			}
			if err == nil && previous.AccountID == account && previous.Kind == kind && previous.ID == target.ID {
				target.Username = strings.TrimSpace(previous.Username)
				if target.Username == "" && previous.AccessHash != 0 {
					return &tg.InputPeerChannel{ChannelID: target.ID, AccessHash: previous.AccessHash}, nil
				}
			}
		}
		if target.Username == "" && cache != nil && api != nil && !bot {
			if err := discoverDialogPeers(ctx, api, cache, account, kind, target.ID); err != nil {
				return nil, err
			}
			cached, err = loadPeer(ctx, cache, account, kind, target.ID)
			if err != nil || cached != nil {
				return cached, err
			}
		}
	}
	if target.Username != "" {
		if target.Kind == tasks.PeerChannel && target.ID > 0 {
			return c.refreshChannelPeer(ctx, sender, cache, account, target)
		}
		peer, err := sender.ResolveDomain(target.Username).AsInputPeer(ctx)
		if err != nil {
			return nil, err
		}
		if target.Kind == tasks.PeerChannel {
			channel, ok := peer.(*tg.InputPeerChannel)
			if !ok || channel.ChannelID == 0 || channel.AccessHash == 0 || (target.ID != 0 && channel.ChannelID != target.ID) {
				return nil, errors.New("telegram channel username resolved to a different or incomplete peer")
			}
			if err := rememberChannel(ctx, cache, account, channel, target.Username); err != nil {
				return nil, err
			}
		}
		if target.Kind == tasks.PeerUser {
			user, ok := peer.(*tg.InputPeerUser)
			if !ok || user.UserID <= 0 || user.AccessHash == 0 || (target.ID != 0 && user.UserID != target.ID) {
				return nil, errors.New("telegram username resolved to a different or incomplete user")
			}
			if cache != nil {
				if err := cache.PutPeer(ctx, store.Peer{AccountID: account, Kind: "user", ID: user.UserID, AccessHash: user.AccessHash, Username: target.Username}); err != nil {
					return nil, err
				}
			}
		}
		return peer, nil
	}
	if target.Kind == tasks.PeerChat && target.ID != 0 {
		return &tg.InputPeerChat{ChatID: target.ID}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, errPeerUnresolved
}

func targetFromPeer(entities tg.Entities, peer tg.PeerClass) tasks.Target {
	switch p := peer.(type) {
	case *tg.PeerUser:
		if user, ok := entities.Users[p.UserID]; ok && user != nil {
			return targetFromTGUser(user)
		}
		return tasks.Target{Kind: tasks.PeerUser, ID: p.UserID}
	case *tg.PeerChat:
		if chat, ok := entities.Chats[p.ChatID]; ok && chat != nil {
			return targetFromTGChat(chat)
		}
		return tasks.Target{Kind: tasks.PeerChat, ID: p.ChatID}
	case *tg.PeerChannel:
		if channel, ok := entities.Channels[p.ChannelID]; ok && channel != nil {
			return targetFromTGChannel(channel)
		}
		return tasks.Target{Kind: tasks.PeerChannel, ID: p.ChannelID}
	default:
		return tasks.Target{}
	}
}

func targetFromTGUser(user *tg.User) tasks.Target {
	if user == nil {
		return tasks.Target{}
	}
	title := strings.TrimSpace(strings.Join([]string{user.FirstName, user.LastName}, " "))
	return tasks.Target{
		Kind:       tasks.PeerUser,
		ID:         user.ID,
		AccessHash: user.AccessHash,
		Username:   user.Username,
		Title:      title,
		IsSelf:     user.Self,
	}
}

func targetFromTGChat(chat *tg.Chat) tasks.Target {
	if chat == nil {
		return tasks.Target{}
	}
	return tasks.Target{
		Kind:  tasks.PeerChat,
		ID:    chat.ID,
		Title: chat.Title,
	}
}

func targetFromTGChannel(channel *tg.Channel) tasks.Target {
	if channel == nil {
		return tasks.Target{}
	}
	return tasks.Target{
		Kind:       tasks.PeerChannel,
		ID:         channel.ID,
		AccessHash: channel.AccessHash,
		Username:   channel.Username,
		Title:      channel.Title,
	}
}

func replyTargetFromMessage(msg *tg.Message, entities tg.Entities) (tasks.Target, bool) {
	replyClass, ok := msg.GetReplyTo()
	if !ok {
		return tasks.Target{}, false
	}
	reply, ok := replyClass.(*tg.MessageReplyHeader)
	if !ok {
		return tasks.Target{}, false
	}
	if from, ok := reply.GetReplyFrom(); ok {
		if peerClass, ok := from.GetFromID(); ok {
			return targetFromPeer(entities, peerClass), true
		}
	}
	if peerClass, ok := reply.GetReplyToPeerID(); ok {
		return targetFromPeer(entities, peerClass), true
	}
	return tasks.Target{}, false
}

func (c *Client) resolveProxy() string {
	if c.cfg.Proxy != "" {
		return c.cfg.Proxy
	}
	for _, env := range []string{"ALL_PROXY", "all_proxy", "HTTPS_PROXY", "https_proxy"} {
		if v := os.Getenv(env); v != "" {
			return v
		}
	}
	return ""
}

func safeProxyLabel(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "configured"
	}
	if !strings.Contains(value, "://") {
		value = "socks5://" + value
	}
	u, err := url.Parse(value)
	if err != nil || u.Host == "" {
		return "configured"
	}
	return u.Scheme + "://" + u.Host
}

func proxyFromURL(raw string) (proxy.Dialer, error) {
	if !strings.Contains(raw, "://") {
		raw = "socks5://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	return proxy.FromURL(u, proxy.Direct)
}

func (c *Client) currentAPI() *tg.Client {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.api
}

func (c *Client) currentSender() *message.Sender {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.sender
}

// probeVideoInfo uses the configured ffprobe executable to extract width,
// height and duration from a video file.
func (c *Client) probeVideoInfo(path string) (w, h int, duration float64, err error) {
	ffprobePath := strings.TrimSpace(c.cfg.FFprobePath)
	if ffprobePath == "" {
		ffprobePath = "ffprobe"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	commandResult, err := processrun.RunWithOptions(ctx, processrun.Options{
		MaxStdoutBytes: processrun.DefaultMaxOutputBytes,
		MaxStderrBytes: 4096,
	}, ffprobePath,
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "stream=width,height",
		"-show_entries", "format=duration",
		"-print_format", "json",
		path,
	)
	if err != nil {
		// ffprobe may echo absolute media paths and container metadata. Keep its
		// bounded stderr private instead of propagating it through delivery errors.
		return 0, 0, 0, errors.New("ffprobe failed")
	}

	return parseVideoProbeOutput([]byte(commandResult.Stdout))
}

func parseVideoProbeOutput(output []byte) (w, h int, duration float64, err error) {
	var probe struct {
		Streams []struct {
			Width  int `json:"width"`
			Height int `json:"height"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(output, &probe); err != nil {
		return 0, 0, 0, fmt.Errorf("ffprobe parse: %w", err)
	}
	if len(probe.Streams) > 0 {
		w = probe.Streams[0].Width
		h = probe.Streams[0].Height
	}
	duration, _ = strconv.ParseFloat(probe.Format.Duration, 64)
	return w, h, duration, nil
}

// extractVideoThumb extracts a single JPEG preview frame so Telegram renders a
// visible video cover instead of a black box with a download arrow on large clips.
func (c *Client) extractVideoThumb(ctx context.Context, path string) (string, func(), error) {
	ffmpegPath := strings.TrimSpace(c.cfg.FFmpegPath)
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	tmpDir, err := os.MkdirTemp("", "gotobot-thumb-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	outPath := filepath.Join(tmpDir, "thumb.jpg")
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := processrun.RunWithOptions(tctx, processrun.Options{
		MaxStdoutBytes: 4096,
		MaxStderrBytes: 4096,
	}, ffmpegPath,
		"-y", "-hide_banner", "-loglevel", "error",
		"-ss", "0.5",
		"-i", path,
		"-frames:v", "1",
		"-vf", "scale=320:-2",
		"-q:v", "5",
		outPath,
	); err != nil {
		// Retry at frame 0 for ultra-short videos.
		if _, err2 := processrun.RunWithOptions(tctx, processrun.Options{
			MaxStdoutBytes: 4096,
			MaxStderrBytes: 4096,
		}, ffmpegPath,
			"-y", "-hide_banner", "-loglevel", "error",
			"-i", path,
			"-frames:v", "1",
			"-vf", "scale=320:-2",
			"-q:v", "5",
			outPath,
		); err2 != nil {
			cleanup()
			return "", nil, err2
		}
	}
	info, err := os.Stat(outPath)
	if err != nil || info.Size() == 0 {
		cleanup()
		return "", nil, errors.New("empty video thumbnail")
	}
	return outPath, cleanup, nil
}
