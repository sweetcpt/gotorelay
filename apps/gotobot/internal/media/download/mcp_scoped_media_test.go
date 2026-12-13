package download

import (
	"bufio"
	"context"
	"image"
	"image/png"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotobot/internal/config"
)

func TestScopedEgressAllowlistAndPinnedDNS(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ platform, host string }{
		{"x", "pbs.twimg.com:443"}, {"instagram", "scontent.cdninstagram.com:443"},
		{"youtube", "rr1.googlevideo.com:443"}, {"bilibili", "upos.bilivideo.com:443"},
	} {
		dialed := ""
		lookup := func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
		}
		dial := func(_ context.Context, _, addr string) (net.Conn, error) { dialed = addr; return nil, nil }
		_, err := scopedDial(ctx, tc.platform, tc.host, lookup, dial)
		if err != nil || dialed != "8.8.8.8:443" {
			t.Fatalf("not pinned: %v %s", err, dialed)
		}
		for _, addr := range []string{"127.0.0.1", "169.254.169.254", "10.1.2.3", "192.168.1.1", "100.64.1.1", "::1", "fc00::1", "::ffff:127.0.0.1", "0.0.0.0", "198.18.0.1"} {
			dialed = ""
			mixed := func(context.Context, string, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr(addr)}, nil
			}
			if _, e := scopedDial(ctx, tc.platform, tc.host, mixed, dial); e == nil || dialed != "" {
				t.Fatalf("unsafe answer %s", addr)
			}
		}
		for _, host := range []string{"127.0.0.1:443", "evil.example:443", "x.com.evil.example:443", "pbs.twimg.com:80", "pbs.twimg.com.:443"} {
			dialed = ""
			if _, e := scopedDial(ctx, tc.platform, host, lookup, dial); e == nil || dialed != "" {
				t.Fatalf("unsafe host %s", host)
			}
		}
	}
}

func TestScopedConnectActualTunnelAndNoPlainHTTP(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &scopedProxy{ctx: ctx, budget: &byteBudget{remaining: 1024}, dial: func(_ context.Context, host string) (net.Conn, error) {
		if host != "pbs.twimg.com:443" {
			t.Error(host)
		}
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			buf := make([]byte, 4)
			if _, e := io.ReadFull(b, buf); e == nil {
				_, _ = b.Write(buf)
			}
		}()
		return a, nil
	}}
	a, b := net.Pipe()
	defer a.Close()
	go func() { defer b.Close(); p.handle(b) }()
	_, _ = io.WriteString(a, "CONNECT pbs.twimg.com:443 HTTP/1.1\r\nHost: pbs.twimg.com:443\r\n\r\n")
	rd := bufio.NewReader(a)
	line, e := rd.ReadString('\n')
	if e != nil || !strings.Contains(line, "200") {
		t.Fatalf("CONNECT: %s %v", line, e)
	}
	_, _ = rd.ReadString('\n')
	_, _ = io.WriteString(a, "test")
	got := make([]byte, 4)
	if _, e = io.ReadFull(rd, got); e != nil || string(got) != "test" {
		t.Fatalf("tunnel: %s %v", got, e)
	}
	a.Close()
	p.dial = func(context.Context, string) (net.Conn, error) { t.Error("plain HTTP reached dial"); return nil, nil }
	c, d := net.Pipe()
	go func() { defer d.Close(); p.handle(d) }()
	_, _ = io.WriteString(c, "GET http://pbs.twimg.com/ HTTP/1.1\r\nHost: pbs.twimg.com\r\n\r\n")
	_, _ = io.ReadAll(c)
	c.Close()
}

func TestScopedArtifactValidation(t *testing.T) {
	d := New(config.Config{})
	dir := t.TempDir()
	f, e := os.Create(filepath.Join(dir, "media-001.png"))
	if e != nil {
		t.Fatal(e)
	}
	if e = png.Encode(f, image.NewRGBA(image.Rect(0, 0, 2, 2))); e != nil {
		t.Fatal(e)
	}
	f.Close()
	files, e := d.validateScopedOutput(context.Background(), dir, 1024)
	if e != nil || len(files) != 1 || files[0].Size <= 0 {
		t.Fatalf("artifact %v %v", files, e)
	}
	if _, e = d.validateScopedOutput(context.Background(), dir, 1); e == nil {
		t.Fatal("size bypass")
	}
	if e = os.WriteFile(filepath.Join(dir, "media-002.jpg"), []byte("not media"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = d.validateScopedOutput(context.Background(), dir, 1024); e == nil {
		t.Fatal("accepted invalid image")
	}
}
