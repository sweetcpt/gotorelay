package ops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"gotobot/internal/server/mcpaction"
)

// ShowroomLiveProbe is the existing public room/status contract used by the
// recorder. The response's is_live field is required; recording snapshots
// are not substituted. Injected only at startup by trusted Go callers/tests.
type ShowroomLiveProbe interface {
	Live(context.Context, string) (bool, error)
}
type fixedShowroomProbe struct{}

var blockedProbeNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
}

func publicProbeIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range blockedProbeNetworks {
		if p.Contains(ip) {
			return false
		}
	}
	// Avoid non-global IPv6 ranges and special transition mechanisms.
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	return true
}
func (fixedShowroomProbe) Live(ctx context.Context, room string) (bool, error) {
	if !showroomRoomKeyPattern.MatchString(room) {
		return false, mcpaction.ErrInvalid
	}
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true, DisableCompression: true, ResponseHeaderTimeout: 10 * time.Second, MaxResponseHeaderBytes: 16 << 10}
	defer tr.CloseIdleConnections()
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, e := net.SplitHostPort(addr)
		if e != nil || host != "www.showroom-live.com" || port != "443" {
			return nil, mcpaction.ErrForbidden
		}
		ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if e != nil || len(ips) == 0 {
			return nil, mcpaction.ErrUnavailable
		}
		for _, ip := range ips {
			if !publicProbeIP(ip) {
				return nil, mcpaction.ErrForbidden
			}
		}
		d := &net.Dialer{Timeout: 5 * time.Second}
		// Pin the address we checked. TLS still verifies the original hostname.
		return d.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
	}
	client := http.Client{Transport: tr, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	u := url.URL{Scheme: "https", Host: "www.showroom-live.com", Path: "/api/room/status", RawQuery: url.Values{"room_url_key": []string{room}}.Encode()}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if e != nil {
		return false, mcpaction.ErrInvalid
	}
	req.Header.Set("Accept", "application/json")
	resp, e := client.Do(req)
	if e != nil {
		return false, mcpaction.ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == 403 || resp.StatusCode == 429 {
		return false, mcpaction.ErrBlocked
	}
	if resp.StatusCode != 200 {
		return false, mcpaction.ErrUnavailable
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, 64<<10+1))
	if e != nil || len(data) > 64<<10 {
		return false, mcpaction.ErrUnavailable
	}
	return decodeShowroomLive(data, room)
}
func decodeShowroomLive(b []byte, room string) (bool, error) {
	var v struct {
		RoomKey string `json:"room_url_key"`
		RoomID  int64  `json:"room_id"`
		IsLive  *bool  `json:"is_live"`
	}
	if json.Unmarshal(b, &v) != nil || v.IsLive == nil || v.RoomID <= 0 || !strings.EqualFold(v.RoomKey, room) {
		return false, mcpaction.ErrUnavailable
	}
	return *v.IsLive, nil
}
func (d *Dashboard) SetMCPShowroomProbe(p ShowroomLiveProbe) { d.mcpShowroomProbe = p }
func (s *MCPReadService) probeConfiguredShowroom(ctx context.Context, alias, room string) (mcpaction.Outcome, error) {
	p := s.d.mcpShowroomProbe
	if p == nil {
		p = fixedShowroomProbe{}
	}
	live, e := p.Live(ctx, room)
	now := time.Now().UTC()
	o := mcpaction.Outcome{Object: alias, BusinessUpdatedAt: now, BusinessFinishedAt: now, LiveState: "unknown", Evidence: "showroom_room_status"}
	if e != nil {
		if errors.Is(e, mcpaction.ErrBlocked) {
			o.State = "blocked"
			o.ErrorCode = "provider_cooldown"
			o.NextAllowedAt = now.Add(30 * time.Minute)
			return o, nil
		}
		o.State = "failed"
		o.ErrorCode = "live_status_unverified"
		return o, nil
	}
	o.State = "succeeded"
	o.LiveState = "offline"
	if live {
		o.LiveState = "live"
	}
	return o, nil
}

// AccountProbe binds to the existing trusted Y2A check; tests inject an offline boundary.
type AccountProbe interface {
	CheckAccount(context.Context, string, string) (string, error)
}

func (d *Dashboard) SetMCPAccountProbe(p AccountProbe) { d.mcpAccountProbe = p }
func (ui *Y2ACookieUI) CheckAccount(ctx context.Context, platform, id string) (string, error) {
	return ui.checkRemote(ctx, platform, id)
}
