// Command login-browser-server hosts the ops dashboard with session login
// enabled so the login flow can be exercised in a real local browser.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"gotobot/internal/server/ops"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:18767", "listen address")
	username := flag.String("username", "preview", "login username for the local preview")
	password := flag.String("password", "preview", "login password for the local preview")
	flag.Parse()

	dir, err := os.MkdirTemp("", "ops-login-preview")
	if err != nil {
		log.Fatal(err)
	}
	store, err := ops.NewStore(filepath.Join(dir, "events.json"), 100)
	if err != nil {
		log.Fatal(err)
	}
	dashboard := ops.NewDashboard(store, "")
	sum := sha256.Sum256([]byte(*password))
	dashboard.SetLoginCredentials(*username, hex.EncodeToString(sum[:]))

	mux := http.NewServeMux()
	dashboard.Register(mux)
	log.Printf("login preview: http://%s/ (credentials configured; password not logged)", *addr)
	log.Fatal(http.ListenAndServe(*addr, mux))
}
