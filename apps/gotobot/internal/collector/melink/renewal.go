package melink

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// Only inspect the configured access token sent on this request. Its exp is
// a scheduling hint, never proof of identity or authorization.
func expiredAccess(token string, now time.Time) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[2] == "" {
		return false
	}
	decode := base64.RawURLEncoding.DecodeString
	header, err := decode(parts[0])
	var meta struct {
		Alg string `json:"alg"`
	}
	if err != nil || json.Unmarshal(header, &meta) != nil || meta.Alg == "" || strings.EqualFold(meta.Alg, "none") {
		return false
	}
	if _, err := decode(parts[2]); err != nil {
		return false
	}
	payload, err := decode(parts[1])
	var claims struct {
		Exp int64 `json:"exp"`
	}
	return err == nil && json.Unmarshal(payload, &claims) == nil && claims.Exp > 0 && claims.Exp <= now.Unix()
}

func emptyObject(data []byte) bool {
	var obj map[string]json.RawMessage
	return json.Unmarshal(data, &obj) == nil && obj != nil && len(obj) == 0
}

// Requests capture the same round with their access token, so even late
// responses share the result after the original refresh has finished.
type authRound struct {
	done chan struct{}
	err  error
}

func (c *Client) recoverAuth(ctx context.Context, round *authRound) error {
	c.mu.Lock()
	if round.done != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-round.done:
			return round.err
		}
	}
	round.done = make(chan struct{})
	c.mu.Unlock()

	err := c.refreshOrLogin(ctx)
	c.mu.Lock()
	round.err = err
	if c.round == round {
		c.round = &authRound{}
	}
	close(round.done)
	c.mu.Unlock()
	return err
}
