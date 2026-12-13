package server

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"gotobot/internal/server/api"
	"gotobot/internal/config"
)

// occupiedLoopbackAddr returns an address that is currently bound, so a second
// bind to it must fail the way a real port conflict does.
func occupiedLoopbackAddr(t *testing.T) (string, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return listener.Addr().String(), func() { _ = listener.Close() }
}

// freeLoopbackAddr returns an address that was bound and released, so it is
// very likely free for the immediate next bind.
func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func TestBindControlPlaneFailsWhenAPIAddressIsTaken(t *testing.T) {
	// Regression: the API bind error used to be logged from a goroutine, so the
	// process kept running and systemd still reported the unit active while no
	// producer could submit a task.
	addr, release := occupiedLoopbackAddr(t)
	defer release()

	control, err := bindTestPlane(addr, "127.0.0.1:0", nil)
	if err == nil {
		control.Close()
		t.Fatal("binding an occupied API address must fail startup")
	}
	if !strings.Contains(err.Error(), "API listener") {
		t.Fatalf("error = %v, want it to name the API listener", err)
	}
}

func TestBindControlPlaneFailsWhenUIAddressIsTaken(t *testing.T) {
	addr, release := occupiedLoopbackAddr(t)
	defer release()

	control, err := bindTestPlane("127.0.0.1:0", addr, nil)
	if err == nil {
		control.Close()
		t.Fatal("binding an occupied panel UI address must fail startup")
	}
	if !strings.Contains(err.Error(), "panel UI listener") {
		t.Fatalf("error = %v, want it to name the panel UI listener", err)
	}
}

func TestBindControlPlaneReleasesAPIListenerWhenUIBindFails(t *testing.T) {
	// A failed second bind must not leak the first socket, otherwise a retry
	// after a transient panel port conflict could never succeed.
	apiAddr := freeLoopbackAddr(t)
	uiAddr, release := occupiedLoopbackAddr(t)
	defer release()

	control, err := bindTestPlane(apiAddr, uiAddr, nil)
	if err == nil {
		control.Close()
		t.Fatal("expected the panel UI bind to fail")
	}

	rebound, err := net.Listen("tcp", apiAddr)
	if err != nil {
		t.Fatalf("API listener was leaked after the panel bind failed: %v", err)
	}
	_ = rebound.Close()
}

func TestControlPlaneServesBothListenersAndShutsDownCleanly(t *testing.T) {
	uiMux := http.NewServeMux()
	uiMux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("panel"))
	})
	control, err := bindTestPlane("127.0.0.1:0", "127.0.0.1:0", uiMux)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	fatal := control.Serve()

	// Both listeners must really accept connections. Serving the API also proves
	// it registered itself for graceful draining.
	if body := fetch(t, "http://"+control.endpoints[1].listener.Addr().String()+"/"); body != "panel" {
		t.Fatalf("panel body = %q, want %q", body, "panel")
	}
	if status := fetchStatus(t, "http://"+control.endpoints[0].listener.Addr().String()+"/health"); status != http.StatusOK {
		t.Fatalf("api /health status = %d, want 200", status)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := control.Shutdown(ctx); err != nil {
		t.Fatalf("graceful shutdown returned an error: %v", err)
	}
	control.wg.Wait()
	select {
	case err := <-fatal:
		t.Fatalf("graceful shutdown was reported as a control-plane failure: %v", err)
	default:
	}
}

func TestControlPlaneReportsADeadListenerAsFatal(t *testing.T) {
	control, err := bindTestPlane("127.0.0.1:0", "127.0.0.1:0", http.NewServeMux())
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()

	fatal := control.Serve()

	// A control-plane listener dying underneath its server is not a normal stop
	// and must bring the process down.
	if err := control.endpoints[1].listener.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-fatal:
		if !strings.Contains(err.Error(), "panel UI server") {
			t.Fatalf("fatal error = %v, want it to name the panel UI server", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a dead control-plane listener was not reported as fatal")
	}
}

func TestGracefulShutdownIsNotAFatalControlPlaneError(t *testing.T) {
	if !isGracefulShutdown(nil) {
		t.Fatal("a nil serve result must count as a normal stop")
	}
	if !isGracefulShutdown(http.ErrServerClosed) {
		t.Fatal("http.ErrServerClosed must count as a normal stop")
	}
	if isGracefulShutdown(errors.New("listen tcp 127.0.0.1:8765: bind: address already in use")) {
		t.Fatal("a real listener failure must stay fatal")
	}
}

func fetch(t *testing.T, url string) string {
	t.Helper()
	response := fetchResponse(t, url)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func fetchStatus(t *testing.T, url string) int {
	t.Helper()
	response := fetchResponse(t, url)
	defer response.Body.Close()
	return response.StatusCode
}

func fetchResponse(t *testing.T, url string) *http.Response {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second}
	var lastErr error
	for attempt := 0; attempt < 50; attempt++ {
		response, err := client.Get(url)
		if err == nil {
			return response
		}
		lastErr = err
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("GET %s: %v", url, lastErr)
	return nil
}

func bindTestPlane(apiAddr, panelAddr string, panel http.Handler) (*ControlPlane, error) {
	return Bind(config.Config{APIListen: apiAddr, OpsUIListen: panelAddr}, api.New(nil, nil, nil, nil, "", nil).HTTPServer(), panel, nil)
}
