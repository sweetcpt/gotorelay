package download

import (
	"context"
	"errors"
	"gotobot/internal/collector"
	collectortiktok "gotobot/internal/collector/tiktok"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"
)

// Deny non-public IPs, pin DNS, disable redirects and proxies. No subprocess
// fallback for scoped media jobs, even when the resolver fails.
var mcpDeniedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
}

func mcpPublicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, n := range mcpDeniedNetworks {
		if n.Contains(ip) {
			return false
		}
	}
	return !ip.Is6() || netip.MustParsePrefix("2000::/3").Contains(ip)
}
func mcpMediaHost(host string) bool {
	if host == "tikdownloader.io" || host == "snaptik.app" {
		return true
	}
	for _, domain := range []string{"tiktokcdn.com", "tiktokcdn-us.com", "tiktokcdn-eu.com", "tiktokv.com", "byteoversea.com", "ibytedtos.com"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}
func mcpMediaRequestAllowed(r *http.Request) bool {
	u := r.URL
	if u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Port() != "" || u.Fragment != "" || !mcpMediaHost(u.Hostname()) || r.Host != u.Host {
		return false
	}
	switch u.Hostname() {
	case "tikdownloader.io":
		return r.Method == "POST" && u.Path == "/api/ajaxSearch" && u.RawQuery == ""
	case "snaptik.app":
		return r.Method == "POST" && u.Path == "/abc2.php" && u.RawQuery == ""
	default:
		return r.Method == "GET"
	}
}

type mcpMediaTransport struct{ inner http.RoundTripper }

func (t mcpMediaTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !mcpMediaRequestAllowed(r) {
		return nil, errors.New("media egress denied")
	}
	return t.inner.RoundTrip(r)
}
func mcpDial(ctx context.Context, network, addr string, lookup func(context.Context, string, string) ([]netip.Addr, error), dial func(context.Context, string, string) (net.Conn, error)) (net.Conn, error) {
	host, port, e := net.SplitHostPort(addr)
	if e != nil || port != "443" || !mcpMediaHost(host) {
		return nil, errors.New("media egress denied")
	}
	ips, e := lookup(ctx, "ip", host)
	if e != nil || len(ips) == 0 {
		return nil, errors.New("media DNS unavailable")
	}
	for _, ip := range ips {
		if !mcpPublicIP(ip) {
			return nil, errors.New("media DNS denied")
		}
	}
	return dial(ctx, network, net.JoinHostPort(ips[0].String(), port))
}
func mcpHTTPClient() *http.Client {
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true, DisableCompression: true, ResponseHeaderTimeout: 20 * time.Second, MaxResponseHeaderBytes: 32 << 10}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return mcpDial(ctx, network, addr, net.DefaultResolver.LookupNetIP, (&net.Dialer{Timeout: 5 * time.Second}).DialContext)
	}
	return &http.Client{Transport: mcpMediaTransport{tr}, Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func (d *Downloader) guardedTikTokDownloader() (tikTokMediaDownloader, error) {
	limit := int64(64 << 20)
	if n := d.cfg.CollectorMaxMediaBytes; n > 0 && n < limit {
		limit = n
	}
	if n := d.cfg.MaxUploadSizeMB; n > 0 && n < 64 {
		limit = min(limit, n<<20)
	}
	c := mcpHTTPClient()
	return collectortiktok.NewMediaDownloader(collectortiktok.MediaDownloaderConfig{
		HTTPClient: c, Direct: collectors.NewMediaDownloader(c, limit), DirectOnly: true, MaxMediaBytes: limit, ValidateMedia: d.validateMCPMP4,
	})
}
func (d *Downloader) validateMCPMP4(ctx context.Context, path string) error {
	f, e := os.Open(path)
	if e != nil {
		return errors.New("media validation failed")
	}
	var head [12]byte
	n, e := f.Read(head[:])
	f.Close()
	if e != nil || n != 12 || string(head[4:8]) != "ftyp" {
		return errors.New("media format denied")
	}
	ffprobe := strings.TrimSpace(d.cfg.FFprobePath)
	if ffprobe == "" {
		ffprobe = "ffprobe"
	}
	runner := d.tikTokProbeRunner
	if runner == nil {
		runner = runCommand
	}
	probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	result, e := runner(probeCtx, ffprobe, "-v", "error", "-protocol_whitelist", "file", "-f", "mov", "-enable_drefs", "0", "-use_absolute_path", "0", "-select_streams", "v:0", "-show_entries", "stream=codec_type", "-of", "default=noprint_wrappers=1:nokey=1", path)
	if e != nil || strings.TrimSpace(result.Stdout) != "video" {
		return errors.New("media validation failed")
	}
	return nil
}
