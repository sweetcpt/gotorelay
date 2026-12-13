// qq-check verifies the actual outgoing client's authentication without sending.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"gotobot/internal/delivery/qqlink"

	"gotobot/internal/media"
)

func main() {
	path := flag.String("config", "", "private QQ configuration path")
	flag.Parse()
	b, err := media.ReadBoundedFile(*path, media.MaxMetadataFileBytes)
	if err != nil {
		fmt.Fprintln(os.Stderr, "QQ configuration unreadable")
		os.Exit(1)
	}
	var cfg qqlink.Config
	if json.Unmarshal(b, &cfg) != nil {
		fmt.Fprintln(os.Stderr, "QQ configuration invalid")
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := qqlink.NewClient(cfg).VerifyCredentials(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("QQ outgoing client authentication verified; messages_sent=0")
}
