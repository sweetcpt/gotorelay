package ops

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const maxInstagramRecoveryGeneration = (1 << 53) - 1

type InstagramPoolRecovery interface {
	RecoverPool(context.Context, int64, int64, bool) error
	RecoverAccount(context.Context, string, int64, int64, bool) error
}

func (d *Dashboard) SetInstagramPoolRecovery(recovery InstagramPoolRecovery) {
	d.instagramPoolRecovery = recovery
}

func (d *Dashboard) instagramRecoveryAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !d.loginEnabled() || !d.hasValidSession(r) {
		http.Error(w, "An authenticated operations session is required", http.StatusUnauthorized)
		return
	}
	if !d.requireAdminWriteForMutation(w, r) {
		return
	}
	if d.instagramPoolRecovery == nil {
		http.Error(w, "Instagram pool recovery is unavailable", http.StatusServiceUnavailable)
		return
	}

	var request struct {
		Source   string `json:"source"`
		Previous *int64 `json:"previous_generation"`
		Next     *int64 `json:"next_generation"`
		Verified bool   `json:"no_orphan_verified"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		http.Error(w, "Invalid recovery request", http.StatusBadRequest)
		return
	}
	source := strings.TrimSpace(request.Source)
	if request.Previous == nil || request.Next == nil || *request.Previous < 0 ||
		*request.Next <= *request.Previous || *request.Next > maxInstagramRecoveryGeneration || !request.Verified || len(source) > 256 ||
		strings.ContainsAny(source, "\r\n\x00") {
		http.Error(w, "Explicit generation change and orphan verification required", http.StatusBadRequest)
		return
	}
	err := d.recoverInstagram(r.Context(), source, *request.Previous, *request.Next, request.Verified, d.auditOperator(r))
	if errors.Is(err, errInstagramRecoveryAudit) {
		http.Error(w, "Could not audit recovery request", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		http.Error(w, "Instagram recovery rejected by the generation or ownership gate", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var errInstagramRecoveryAudit = errors.New("could not audit Instagram recovery")

func (d *Dashboard) recoverInstagram(ctx context.Context, source string, previous, next int64, verified bool, operator string) error {
	if d.manager == nil || d.instagramPoolRecovery == nil {
		return errInstagramRecoveryAudit
	}
	scope := "pool"
	if source != "" {
		scope = "account"
	}
	details := fmt.Sprintf("%s generation %d to %d by %s", scope, previous, next, operator)
	if err := d.manager.AddAudit("instagram.recover.request", "instagram_shared", details); err != nil {
		return errInstagramRecoveryAudit
	}
	if source == "" {
		return d.instagramPoolRecovery.RecoverPool(ctx, previous, next, verified)
	}
	return d.instagramPoolRecovery.RecoverAccount(ctx, source, previous, next, verified)
}
