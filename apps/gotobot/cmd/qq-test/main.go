// qq-test sends one explicitly authorized text test with a durable receipt.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gotobot/internal/delivery/qqlink"

	"gotobot/internal/media"
)

func main() {
	path := flag.String("config", "", "private QQ config")
	group := flag.String("expected-group", "", "explicitly authorized QQ group number")
	send := flag.Bool("send-text-test", false, "send exactly one test if no prior attempt exists")
	flag.Parse()
	if !*send || *group == "" {
		fmt.Fprintln(os.Stderr, "explicit test flag and expected group required")
		os.Exit(1)
	}
	b, err := media.ReadBoundedFile(*path, media.MaxMetadataFileBytes)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config unreadable")
		os.Exit(1)
	}
	var envelope struct {
		Group string `json:"target_group_number"`
	}
	var cfg qqlink.Config
	if json.Unmarshal(b, &cfg) != nil || json.Unmarshal(b, &envelope) != nil || envelope.Group != *group || cfg.Group == "" || !cfg.Enabled {
		fmt.Fprintln(os.Stderr, "target not authorized or disabled")
		os.Exit(1)
	}
	statePath := filepath.Join(filepath.Dir(*path), "explicit-go-text-test-20261027.json")
	if _, err := os.Stat(statePath); err == nil || !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(os.Stderr, "prior test attempt exists; refusing blind resend")
		os.Exit(1)
	}
	// A separate attempt is allowed only after the prior HTTP test was rejected.
	prior, err := media.ReadBoundedFile(filepath.Join(filepath.Dir(*path), "explicit-text-test-20261027.json"), media.MaxMetadataFileBytes)
	var previous struct {
		Status string `json:"status"`
		Code   int    `json:"code"`
	}
	if err != nil || json.Unmarshal(prior, &previous) != nil || previous.Status != "rejected" || previous.Code != 40034105 {
		fmt.Fprintln(os.Stderr, "prior result is not a confirmed permission rejection")
		os.Exit(1)
	}
	now := time.Now().UTC()
	jst := now.In(time.FixedZone("JST", 9*3600))
	text := "【QQ 转发测试】\n这是一条经你授权发送的测试消息，用于验证本群主动发言。\n测试时间：" + jst.Format("2006-01-02 15:04:05 JST") + "\n此消息不是成员发布的内容。"
	state := map[string]any{"status": "sending", "group_number": *group, "time_utc": now.Format(time.RFC3339), "text": text, "authorized": true}
	save := func() error {
		data, e := json.MarshalIndent(state, "", "  ")
		if e != nil {
			return e
		}
		return qqlink.DurableWrite(statePath, data)
	}
	if save() != nil {
		fmt.Fprintln(os.Stderr, "intent persistence failed; no send")
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	receipt, err := qqlink.NewClient(cfg).Send(ctx, qqlink.Operation{Text: text, Status: "sending"})
	if err != nil {
		state["status"] = "uncertain"
		var rejection *qqlink.RejectedError
		if errors.As(err, &rejection) {
			state["status"] = "rejected"
			state["http"] = rejection.HTTP
			state["code"] = rejection.Code
		}
	} else {
		state["status"] = "done"
		state["receipt"] = receipt
	}
	if save() != nil {
		fmt.Fprintln(os.Stderr, "test result persistence failed; verify actual delivery before retry")
		os.Exit(1)
	}
	delete(state, "text")
	out, _ := json.Marshal(state)
	fmt.Println(string(out))
}
