package download

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The CONNECT proxy is reachable only through the private per-job Unix socket.
// The extractor namespace has no external interface and cannot use host DNS.
// Every tunnel is domain-allowed, resolves once, verifies ALL IP answers, and
// dials exactly the verified address. No general HTTP forward proxy exists.
func scopedHost(platform, host string) bool {
	if host != strings.ToLower(host) || strings.HasSuffix(host, ".") || net.ParseIP(host) != nil {
		return false
	}
	domains := map[string][]string{
		"x":         {"x.com", "twitter.com", "twimg.com"},
		"instagram": {"instagram.com", "cdninstagram.com", "fbcdn.net"},
		"youtube":   {"youtube.com", "youtubei.googleapis.com", "googlevideo.com", "ytimg.com"},
		"bilibili":  {"bilibili.com", "bilivideo.com", "bilivideo.cn", "hdslb.com"},
	}[platform]
	for _, d := range domains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

type scopedLookup func(context.Context, string, string) ([]netip.Addr, error)
type scopedDialer func(context.Context, string, string) (net.Conn, error)

func scopedDial(ctx context.Context, platform, authority string, lookup scopedLookup, dial scopedDialer) (net.Conn, error) {
	host, port, e := net.SplitHostPort(authority)
	if e != nil || port != "443" || !scopedHost(platform, host) || authority != host+":443" {
		return nil, errors.New("scoped destination denied")
	}
	ips, e := lookup(ctx, "ip", host)
	if e != nil || len(ips) == 0 || len(ips) > 32 {
		return nil, errors.New("scoped DNS unavailable")
	}
	for _, ip := range ips {
		if !mcpPublicIP(ip) {
			return nil, errors.New("scoped address denied")
		}
	}
	return dial(ctx, "tcp", net.JoinHostPort(ips[0].String(), "443"))
}

type byteBudget struct {
	mu        sync.Mutex
	remaining int64
}

func (b *byteBudget) take(n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if int64(n) > b.remaining {
		b.remaining = 0
		return false
	}
	b.remaining -= int64(n)
	return true
}

type budgetWriter struct {
	w io.Writer
	b *byteBudget
}

func (w budgetWriter) Write(p []byte) (int, error) {
	if !w.b.take(len(p)) {
		return 0, errors.New("scoped network byte budget exceeded")
	}
	return w.w.Write(p)
}

type scopedProxy struct {
	ctx      context.Context
	cancel   context.CancelFunc
	listener net.Listener
	dir      string
	wg       sync.WaitGroup
	slots    chan struct{}
	budget   *byteBudget
	dial     func(context.Context, string) (net.Conn, error)
}

func newScopedProxy(ctx context.Context, platform string, limit int64) (*scopedProxy, error) {
	// Use a short Unix socket path under a private system temp directory.
	// The sandbox mounts only this socket, not the host directory.
	dir, e := os.MkdirTemp("", "gr-egress-")
	if e != nil {
		return nil, e
	}
	l, e := net.Listen("unix", filepath.Join(dir, "proxy.sock"))
	if e != nil {
		os.RemoveAll(dir)
		return nil, e
	}
	if e = os.Chmod(filepath.Join(dir, "proxy.sock"), 0600); e != nil {
		l.Close()
		os.RemoveAll(dir)
		return nil, e
	}
	proxyCtx, cancel := context.WithCancel(ctx)
	p := &scopedProxy{ctx: proxyCtx, cancel: cancel, listener: l, dir: dir, slots: make(chan struct{}, 4), budget: &byteBudget{remaining: limit}, dial: func(ctx context.Context, host string) (net.Conn, error) {
		return scopedDial(ctx, platform, host, net.DefaultResolver.LookupNetIP, (&net.Dialer{Timeout: 8 * time.Second}).DialContext)
	}}
	p.wg.Add(1)
	go p.serve()
	return p, nil
}
func (p *scopedProxy) path() string { return filepath.Join(p.dir, "proxy.sock") }
func (p *scopedProxy) close()       { p.cancel(); p.listener.Close(); p.wg.Wait(); os.RemoveAll(p.dir) }
func (p *scopedProxy) serve() {
	defer p.wg.Done()
	defer p.listener.Close()
	for accepted := 0; accepted < 256; accepted++ {
		c, e := p.listener.Accept()
		if e != nil {
			return
		}
		select {
		case p.slots <- struct{}{}:
			p.wg.Add(1)
			go func() { defer p.wg.Done(); defer func() { <-p.slots }(); defer c.Close(); p.handle(c) }()
		default:
			c.Close()
		}
	}
}
func (p *scopedProxy) handle(c net.Conn) {
	stop := context.AfterFunc(p.ctx, func() { c.Close() })
	defer stop()
	_ = c.SetDeadline(time.Now().Add(5 * time.Minute))
	// Parse only bounded CONNECT headers. Reject bodies and all plain HTTP.
	// The reader is bounded separately from the TLS tunnel.
	reader := bufio.NewReaderSize(c, 8192)
	var header strings.Builder
	for {
		line, e := reader.ReadSlice('\n')
		if e != nil || header.Len()+len(line) > 8192 {
			return
		}
		header.Write(line)
		if string(line) == "\r\n" {
			break
		}
	}
	req, e := http.ReadRequest(bufio.NewReader(strings.NewReader(header.String())))
	if e != nil || req.Method != "CONNECT" || req.RequestURI != req.Host || req.ContentLength > 0 || len(req.TransferEncoding) > 0 || req.URL == nil {
		return
	}
	upstream, e := p.dial(p.ctx, req.Host)
	if e != nil {
		_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
		return
	}
	defer upstream.Close()
	stop2 := context.AfterFunc(p.ctx, func() { upstream.Close() })
	defer stop2()
	_ = upstream.SetDeadline(time.Now().Add(5 * time.Minute))
	if _, e = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); e != nil {
		return
	}
	// Bounded in BOTH directions, including all TLS traffic and retries.
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(budgetWriter{upstream, p.budget}, reader)
		_ = upstream.Close()
		_ = c.Close()
	}()
	_, _ = io.Copy(budgetWriter{c, p.budget}, upstream)
	_ = upstream.Close()
	_ = c.Close()
	<-done
}
