package ops

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
)

type SourceIdentityResolveRequest struct {
	Platform AccountPlatform `json:"platform"`
	Input    string          `json:"input"`
}

func (d *Dashboard) SetSourceIdentityResolver(resolver SourceIdentityResolver) {
	d.sourceIdentityResolver = resolver
}

// SourceOptions exposes the already API-safe local source catalog to the
// resolver configured by cmd/gotobot. The returned slice contains no credentials.
func (d *Dashboard) SourceOptions() ([]SourceOption, error) {
	return d.sourceOptions()
}

func (d *Dashboard) sourceIdentityResolveAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !d.requireAdminWrite(w, r) {
		return
	}
	if d.sourceIdentityResolver == nil {
		http.Error(w, "来源身份自动识别尚未配置", http.StatusServiceUnavailable)
		return
	}
	var request SourceIdentityResolveRequest
	if err := decodeJSON(w, r, &request); err != nil {
		http.Error(w, "请求格式无效", http.StatusBadRequest)
		return
	}
	request.Platform = AccountPlatform(strings.ToLower(strings.TrimSpace(string(request.Platform))))
	started := time.Now()
	resolution, err := d.sourceIdentityResolver.Resolve(r.Context(), request.Platform, request.Input)
	if err != nil {
		status := sourceIdentityHTTPStatus(err)
		message := "来源身份识别失败"
		var identityErr *SourceIdentityError
		if errors.As(err, &identityErr) && strings.TrimSpace(identityErr.Message) != "" {
			message = identityErr.Message
		}
		log.Printf("source identity resolve failed platform=%s status=%d elapsed=%s", request.Platform, status, time.Since(started).Round(time.Millisecond))
		http.Error(w, message, status)
		return
	}
	if err := resolution.validate(); err != nil {
		log.Printf("source identity resolver returned invalid result platform=%s elapsed=%s", request.Platform, time.Since(started).Round(time.Millisecond))
		http.Error(w, "来源身份识别结果无效", http.StatusBadGateway)
		return
	}
	log.Printf("source identity resolved platform=%s provider=%s verified=%t elapsed=%s", resolution.Platform, resolution.Provider, resolution.Verified, time.Since(started).Round(time.Millisecond))
	writeJSON(w, resolution, http.StatusOK)
}
