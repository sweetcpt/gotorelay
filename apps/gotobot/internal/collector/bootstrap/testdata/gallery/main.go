// Offline gallery-dl stand-in. No network access or credential reads.
package main

import (
	"fmt"
	"os"
	"strings"
)

func main() {
	if len(os.Args) < 4 || os.Args[1] != "--cookies" {
		os.Exit(2)
	}
	if info, err := os.Stat(os.Args[2]); err != nil || !info.Mode().IsRegular() {
		os.Exit(2)
	}
	args := strings.Join(os.Args[3:], " ")
	var stream string
	switch {
	case strings.Contains(args, "extractor.instagram.include=stories") && strings.Contains(args, "stories/creator/"):
		stream = "stories"
	case strings.Contains(args, "extractor.instagram.include=posts,reels") && strings.Contains(args, "instagram.com/creator/"):
		stream = "feed"
	default:
		os.Exit(2)
	}
	f, err := os.OpenFile(os.Args[0]+".calls", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		os.Exit(3)
	}
	if _, err = fmt.Fprintln(f, stream); err != nil {
		os.Exit(3)
	}
	if f.Close() != nil {
		os.Exit(3)
	}
	fmt.Println(`[3,"https://cdn.instagram.test/photo.jpg",{"post_id":"post","media_id":"201","extension":"jpg","type":"image"}]`)
}
