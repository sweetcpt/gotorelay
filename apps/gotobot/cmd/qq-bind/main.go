// qq-bind receives an explicit group binding command without sending messages.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"gotobot/internal/media"
)

func request(ctx context.Context, method, url, token string, payload any, out any) error {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "QQBot "+token)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return errors.New("API transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("API HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func save(path string, cfg map[string]any) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".binding-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func run(path string, lifetime time.Duration) error {
	b, err := media.ReadBoundedFile(path, media.MaxMetadataFileBytes)
	if err != nil {
		return errors.New("config unavailable")
	}
	var cfg map[string]any
	if err = json.Unmarshal(b, &cfg); err != nil {
		return errors.New("config invalid")
	}
	app, _ := cfg["app_id"].(string)
	secret, _ := cfg["client_secret"].(string)
	group, _ := cfg["target_group_number"].(string)
	if app == "" || secret == "" || group == "" {
		return errors.New("config fields missing")
	}
	if v, _ := cfg["target_group_openid"].(string); v != "" {
		return errors.New("already bound; refusing replacement")
	}
	ctx, cancel := context.WithTimeout(context.Background(), lifetime)
	defer cancel()
	var auth struct {
		Token string `json:"access_token"`
	}
	if err = request(ctx, "POST", "https://bots.qq.com/app/getAppAccessToken", "", map[string]string{"appId": app, "clientSecret": secret}, &auth); err != nil {
		return err
	}
	if auth.Token == "" {
		return errors.New("token missing")
	}
	var gateway struct {
		URL string `json:"url"`
	}
	if err = request(ctx, "GET", "https://api.sgroup.qq.com/gateway/bot", auth.Token, nil, &gateway); err != nil {
		return err
	}
	if !strings.HasPrefix(gateway.URL, "wss://") {
		return errors.New("invalid gateway URL")
	}
	conn, _, err := websocket.Dial(ctx, gateway.URL, nil)
	if err != nil {
		return errors.New("gateway connection failed")
	}
	defer conn.CloseNow()
	var hello struct {
		Op int `json:"op"`
		D  struct {
			Interval int `json:"heartbeat_interval"`
		} `json:"d"`
	}
	if err = wsjson.Read(ctx, conn, &hello); err != nil || hello.Op != 10 || hello.D.Interval < 1000 {
		return errors.New("gateway hello failed")
	}
	if err = wsjson.Write(ctx, conn, map[string]any{"op": 2, "d": map[string]any{"token": "QQBot " + auth.Token, "intents": 1 << 25, "shard": []int{0, 1}}}); err != nil {
		return errors.New("gateway identify failed")
	}
	// Only heartbeat and identify frames are sent; no message endpoint is called.
	seq := make(chan json.RawMessage, 1)
	go func() {
		ticker := time.NewTicker(time.Duration(hello.D.Interval) * time.Millisecond)
		defer ticker.Stop()
		var last json.RawMessage = json.RawMessage("null")
		for {
			select {
			case <-ctx.Done():
				return
			case s := <-seq:
				last = s
			case <-ticker.C:
				if wsjson.Write(ctx, conn, map[string]any{"op": 1, "d": last}) != nil {
					cancel()
					return
				}
			}
		}
	}()
	for {
		var event struct {
			Op   int             `json:"op"`
			Type string          `json:"t"`
			Seq  json.RawMessage `json:"s"`
			D    struct {
				Group   string `json:"group_openid"`
				Content string `json:"content"`
			} `json:"d"`
		}
		if wsjson.Read(ctx, conn, &event) != nil {
			return errors.New("gateway closed or binding timed out")
		}
		if len(event.Seq) > 0 {
			select {
			case <-seq:
			default:
			}
			seq <- event.Seq
		}
		if event.Op == 7 || event.Op == 9 {
			return errors.New("gateway reconnect or session rejected")
		}
		if event.Type == "READY" {
			fmt.Println("gateway_ready; waiting_for_explicit_group_binding")
		}
		if event.Type != "GROUP_AT_MESSAGE_CREATE" || event.D.Group == "" {
			continue
		}
		// Require the exact command suffix after QQ's mention, never bind on any group event.
		content := strings.TrimSpace(event.D.Content)
		if i := strings.LastIndex(content, ">"); i >= 0 {
			content = strings.TrimSpace(content[i+1:])
		}
		if content != "绑定"+group {
			continue
		}
		cfg["target_group_openid"] = event.D.Group
		cfg["bound_at"] = time.Now().UTC().Format(time.RFC3339)
		cfg["binding_method"] = "explicit_group_at_command"
		cfg["enabled"] = false
		if err = save(path, cfg); err != nil {
			return errors.New("binding persistence failed")
		}
		fmt.Println("group_bound; forwarding_remains_disabled; no_message_sent")
		return nil
	}
}

func main() {
	path := flag.String("config", "", "private configuration path")
	duration := flag.Duration("duration", 20*time.Minute, "maximum binding wait")
	flag.Parse()
	if err := run(*path, *duration); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
