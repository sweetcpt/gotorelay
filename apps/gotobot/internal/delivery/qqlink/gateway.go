package qqlink

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// Gateway keeps the official bot service online. Incoming group content is
// neither logged nor answered; LINK collection remains the sole producer.
type Gateway struct {
	client              *Client
	path                string
	ready               *atomic.Bool
	allowTestWS         bool
	groupNumbers        map[string]string
	pendingGroupNumbers map[string]struct{}
	bindRequests        chan<- GroupBindingRequest
	groupMu             sync.RWMutex
	status              struct {
		Connected            bool            `json:"connected"`
		ReadyAt              time.Time       `json:"ready_at,omitempty"`
		HeartbeatAt          time.Time       `json:"heartbeat_ack_at,omitempty"`
		ActiveAllowed        *bool           `json:"active_allowed,omitempty"`
		ActiveAllowedByGroup map[string]bool `json:"active_allowed_by_group,omitempty"`
		Error                string          `json:"last_error,omitempty"`
	}
}

func (g *Gateway) save() error {
	b, err := json.MarshalIndent(g.status, "", "  ")
	if err != nil {
		return err
	}
	return DurableWrite(g.path, b)
}
func (g *Gateway) Run(ctx context.Context) {
	backoff := 5 * time.Second
	for ctx.Err() == nil {
		err := g.connect(ctx)
		if ctx.Err() != nil {
			return
		}
		g.status.Error = "gateway disconnected; reconnect pending"
		_ = g.save()
		if err != nil {
			log.Print("QQ LINK gateway disconnected; retrying with backoff")
		}
		if !g.status.ReadyAt.IsZero() && time.Since(g.status.ReadyAt) > time.Minute {
			backoff = 5 * time.Second
		}
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		backoff = min(backoff*2, 5*time.Minute)
	}
}
func (g *Gateway) connect(parent context.Context) error {
	g.ready.Store(false)
	defer func() { g.ready.Store(false); g.status.Connected = false; _ = g.save() }()
	authCtx, authCancel := context.WithTimeout(parent, 30*time.Second)
	if err := g.client.authenticate(authCtx); err != nil {
		authCancel()
		return err
	}
	req, err := http.NewRequestWithContext(authCtx, "GET", g.client.base+"/gateway/bot", nil)
	if err != nil {
		authCancel()
		return errors.New("gateway request invalid")
	}
	req.Header.Set("Authorization", "QQBot "+g.client.token)
	req.Header.Set("X-Union-Appid", g.client.cfg.AppID)
	resp, err := g.client.http.Do(req)
	if err != nil {
		authCancel()
		return errors.New("gateway lookup failed")
	}
	var info struct {
		URL string `json:"url"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info)
	resp.Body.Close()
	authCancel()
	if resp.StatusCode != 200 || decodeErr != nil || (!strings.HasPrefix(info.URL, "wss://") && !(g.allowTestWS && strings.HasPrefix(info.URL, "ws://127.0.0.1:"))) {
		return errors.New("gateway endpoint invalid")
	}
	// Re-authenticate before the token expiry even if the socket remains open.
	ctx, cancel := context.WithDeadline(parent, g.client.expires.Add(-time.Minute))
	defer cancel()
	dialCtx, dialCancel := context.WithTimeout(ctx, 20*time.Second)
	conn, _, err := websocket.Dial(dialCtx, info.URL, nil)
	dialCancel()
	if err != nil {
		return errors.New("gateway dial failed")
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)
	var hello struct {
		Op int `json:"op"`
		D  struct {
			Interval int `json:"heartbeat_interval"`
		} `json:"d"`
	}
	helloCtx, helloCancel := context.WithTimeout(ctx, 15*time.Second)
	err = wsjson.Read(helloCtx, conn, &hello)
	helloCancel()
	if err != nil || hello.Op != 10 || hello.D.Interval < 1000 || hello.D.Interval > 120000 {
		return errors.New("gateway hello invalid")
	}
	if wsjson.Write(ctx, conn, map[string]any{"op": 2, "d": map[string]any{"token": "QQBot " + g.client.token, "intents": 1 << 25, "shard": []int{0, 1}}}) != nil {
		return errors.New("gateway identify failed")
	}
	var seq atomic.Int64
	var ack atomic.Bool
	ack.Store(true)
	beatDone := make(chan struct{})
	go func() {
		defer close(beatDone)
		t := time.NewTicker(time.Duration(hello.D.Interval) * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if !ack.Swap(false) {
					cancel()
					return
				}
				var last any
				if n := seq.Load(); n > 0 {
					last = n
				}
				if wsjson.Write(ctx, conn, map[string]any{"op": 1, "d": last}) != nil {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-beatDone }()
	for {
		var event struct {
			Op   int    `json:"op"`
			Seq  int64  `json:"s"`
			Type string `json:"t"`
			D    struct {
				Group   string `json:"group_openid"`
				Content string `json:"content"`
			} `json:"d"`
		}
		if wsjson.Read(ctx, conn, &event) != nil {
			return errors.New("gateway read failed")
		}
		if event.Seq > 0 {
			seq.Store(event.Seq)
		}
		switch event.Op {
		case 7, 9:
			return errors.New("gateway reconnect requested")
		case 11:
			ack.Store(true)
			g.status.HeartbeatAt = time.Now().UTC()
			if g.save() != nil {
				return errors.New("gateway status save failed")
			}
		case 1:
			if wsjson.Write(ctx, conn, map[string]any{"op": 1, "d": seq.Load()}) != nil {
				return errors.New("gateway heartbeat failed")
			}
		}
		if event.Type == "READY" {
			g.status.Connected = true
			g.status.ReadyAt = time.Now().UTC()
			g.status.Error = ""
			if g.save() != nil {
				return errors.New("gateway READY save failed")
			}
			g.ready.Store(true)
			log.Print("QQ LINK gateway ready")
		}
		number, tracked := g.groupNumber(event.D.Group)
		if !tracked && len(g.groupNumbers) == 0 && event.D.Group == g.client.cfg.Group {
			number, tracked = g.client.cfg.TargetGroupNumber, true
		}
		if tracked && (event.Type == "GROUP_MSG_RECEIVE" || event.Type == "GROUP_MSG_REJECT") {
			allowed := event.Type == "GROUP_MSG_RECEIVE"
			if g.status.ActiveAllowedByGroup == nil {
				g.status.ActiveAllowedByGroup = make(map[string]bool)
			}
			g.status.ActiveAllowedByGroup[number] = allowed
			if event.D.Group == g.client.cfg.Group {
				g.status.ActiveAllowed = &allowed
			}
			if g.save() != nil {
				return errors.New("gateway permission status save failed")
			}
		}
		if event.Type == "GROUP_AT_MESSAGE_CREATE" && event.D.Group != "" && g.bindRequests != nil {
			if _, alreadyTracked := g.groupNumber(event.D.Group); alreadyTracked {
				continue
			}
			command := strings.TrimSpace(event.D.Content)
			if i := strings.LastIndex(command, ">"); i >= 0 {
				command = strings.TrimSpace(command[i+1:])
			}
			if strings.HasPrefix(command, "绑定") {
				number := strings.TrimPrefix(command, "绑定")
				if _, pending := g.pendingGroupNumbers[number]; pending && number != "" {
					select {
					case g.bindRequests <- GroupBindingRequest{GroupNumber: number, GroupOpenID: event.D.Group}:
					default:
						log.Print("QQ LINK group binding queue full; request ignored")
					}
				}
			}
		}
	}
}

func (g *Gateway) groupNumber(groupOpenID string) (string, bool) {
	g.groupMu.RLock()
	defer g.groupMu.RUnlock()
	number, ok := g.groupNumbers[groupOpenID]
	return number, ok
}

func (g *Gateway) addGroupBinding(groupOpenID, groupNumber string) {
	if g == nil || groupOpenID == "" || groupNumber == "" {
		return
	}
	g.groupMu.Lock()
	defer g.groupMu.Unlock()
	g.groupNumbers[groupOpenID] = groupNumber
}
