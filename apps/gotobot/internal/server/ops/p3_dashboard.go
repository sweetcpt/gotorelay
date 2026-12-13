package ops

import (
	"net/http"
	"strings"
	"time"
)

func (d *Dashboard) p3API(w http.ResponseWriter, r *http.Request, remainder string) {
	if d.p3 == nil {
		http.Error(w, "P3 configuration is unavailable", http.StatusServiceUnavailable)
		return
	}
	parts := strings.Split(strings.Trim(remainder, "/"), "/")
	if remainder == "" {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		group, room := r.URL.Query().Get("group"), r.URL.Query().Get("room")
		effective, err := d.p3.Effective(group, room)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"snapshot": d.p3.Snapshot(), "effective": effective}, http.StatusOK)
		return
	}
	switch parts[0] {
	case "accounts":
		d.p3AccountsAPI(w, r, parts[1:])
	case "config":
		d.p3ConfigAPI(w, r, parts[1:])
	default:
		http.NotFound(w, r)
	}
}

func (d *Dashboard) p3AccountsAPI(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) == 0 {
		if r.Method == http.MethodGet {
			writeJSON(w, d.p3.Accounts(), http.StatusOK)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !d.requireAdminWrite(w, r) {
			return
		}
		var account P3Account
		if err := decodeJSON(w, r, &account); err != nil {
			http.Error(w, "Invalid account", http.StatusBadRequest)
			return
		}
		if err := d.p3.UpsertAccount(account); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = d.manager.AddAudit("p3.account.upsert", account.ID, account.DisplayName)
		writeJSON(w, redactP3Account(account), http.StatusCreated)
		return
	}
	if len(parts) != 2 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	id := parts[0]
	switch parts[1] {
	case "qr":
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !d.requireAdminWrite(w, r) {
			return
		}
		account, err := d.p3.BeginQR(id, time.Now().UTC())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = d.manager.AddAudit("p3.account.qr.start", id, "simulated QR session")
		writeJSON(w, map[string]any{"account": redactP3Account(account), "qr_code": "SIMULATED_QR:" + account.QRSessionID}, http.StatusOK)
	case "status":
		if r.Method != http.MethodPut {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !d.requireAdminWrite(w, r) {
			return
		}
		var request struct {
			Enabled bool            `json:"enabled"`
			Status  P3AccountStatus `json:"status"`
		}
		if err := decodeJSON(w, r, &request); err != nil {
			http.Error(w, "Invalid account status", http.StatusBadRequest)
			return
		}
		if err := d.p3.SetAccountStatus(id, request.Enabled, request.Status); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]string{"status": "updated"}, http.StatusOK)
	default:
		http.NotFound(w, r)
	}
}

func (d *Dashboard) p3ConfigAPI(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) == 0 {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !d.requireAdminWrite(w, r) {
		return
	}
	var config P3RouteConfig
	if err := decodeJSON(w, r, &config); err != nil {
		http.Error(w, "Invalid P3 route config", http.StatusBadRequest)
		return
	}
	id := ""
	if len(parts) > 1 {
		id = parts[1]
	}
	var err error
	switch parts[0] {
	case "global":
		err = d.p3.SetGlobal(config)
	case "groups":
		err = d.p3.SetGroup(id, config)
	case "rooms":
		err = d.p3.SetRoom(id, config)
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_ = d.manager.AddAudit("p3.config.update", parts[0]+":"+id, "route configuration updated")
	writeJSON(w, map[string]string{"status": "updated"}, http.StatusOK)
}

func redactP3Account(account P3Account) P3Account {
	account.Cookie = ""
	return account
}
