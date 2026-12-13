package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"gotobot/internal/media/missav"
)

func main() {
	var opts missav.Options
	flag.StringVar(&opts.URL, "url", "", "missav page URL")
	flag.StringVar(&opts.BrowserScriptPath, "browser-script", "", "browser-assisted capture script")
	flag.StringVar(&opts.BrowserRunner, "browser-runner", "node", "browser script runner")
	flag.StringVar(&opts.CookiesPath, "cookies", "", "cookies.txt in Netscape format")
	flag.DurationVar(&opts.Timeout, "timeout", 30*time.Minute, "overall timeout")
	flag.Parse()

	if opts.URL == "" {
		flag.Usage()
		os.Exit(2)
	}

	result, err := missav.Resolve(context.Background(), opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "missav-helper failed: %v\n", err)
		os.Exit(1)
	}

	payload, err := json.Marshal(result)
	if err != nil {
		log.Fatalf("marshal result: %v", err)
	}
	if _, err := os.Stdout.Write(append(payload, '\n')); err != nil {
		log.Fatalf("write result: %v", err)
	}
}
