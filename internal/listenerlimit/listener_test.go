package listenerlimit

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestParse(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	for _, tc := range []struct {
		input string
		want  int
		ok    bool
	}{
		{"", 0, true}, {"  ", 0, true}, {"0", 0, true}, {" 72 ", 72, true}, {"007", 7, true},
		{strconv.Itoa(maxInt), maxInt, true},
		{"-1", 0, false}, {"+1", 0, false}, {"1e3", 0, false}, {"0x10", 0, false}, {"1_000", 0, false},
		{strconv.FormatUint(uint64(maxInt)+1, 10), 0, false},
	} {
		t.Run(tc.input, func(t *testing.T) {
			got, err := Parse(tc.input)
			if got != tc.want || (err == nil) != tc.ok {
				t.Fatalf("Parse(%q) = %d, %v; want %d, ok=%t", tc.input, got, err, tc.want, tc.ok)
			}
		})
	}
}

type stubListener struct {
	net.Listener
	accept func() (net.Conn, error)
	close  func() error
}

func (l *stubListener) Accept() (net.Conn, error) { return l.accept() }
func (l *stubListener) Close() error              { return l.close() }

type acceptResult struct {
	conn net.Conn
	err  error
}

func acceptAsync(listener net.Listener) <-chan acceptResult {
	result := make(chan acceptResult, 1)
	go func() {
		conn, err := listener.Accept()
		result <- acceptResult{conn, err}
	}()
	return result
}

func TestWrapDoesNotChangeUnlimitedListener(t *testing.T) {
	raw := &stubListener{}
	if got := Wrap(raw, 0); got != raw {
		t.Fatal("unlimited mode should retain the unwrapped listener and connection types")
	}
}

func TestPermitReturnedAfterAcceptErrorAndOnlyOnceOnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		acceptErr := errors.New("test accept error")
		firstConn, firstPeer := net.Pipe()
		secondConn, secondPeer := net.Pipe()
		defer firstPeer.Close()
		defer secondPeer.Close()
		queue := make(chan acceptResult, 3)
		queue <- acceptResult{err: acceptErr}
		queue <- acceptResult{conn: firstConn}
		queue <- acceptResult{conn: secondConn}
		raw := &stubListener{
			accept: func() (net.Conn, error) { res := <-queue; return res.conn, res.err },
			close:  func() error { return nil },
		}
		listener := Wrap(raw, 1)
		defer listener.Close()
		if _, err := listener.Accept(); !errors.Is(err, acceptErr) {
			t.Fatalf("expected underlying accept error, got %v", err)
		}
		first, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		waiting := acceptAsync(listener)
		synctest.Wait()
		select {
		case <-waiting:
			t.Fatal("Accept returned while the only permit was still held")
		default:
		}
		if len(queue) != 1 {
			t.Fatal("underlying Accept was called while at capacity")
		}
		var closes sync.WaitGroup
		for range 4 {
			closes.Go(func() {
				if err := first.Close(); err != nil {
					t.Errorf("repeat Close: %v", err)
				}
			})
		}
		closes.Wait()
		second := <-waiting
		if second.err != nil {
			t.Fatal(second.err)
		}
		if err := second.conn.Close(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCloseUnblocksAcceptAtCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn, peer := net.Pipe()
		defer peer.Close()
		listenerErr := errors.New("test listener close error")
		closeCalls := 0
		raw := &stubListener{
			accept: func() (net.Conn, error) { return conn, nil },
			close:  func() error { closeCalls++; return listenerErr },
		}
		listener := Wrap(raw, 1)
		first, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer first.Close()
		waiting := acceptAsync(listener)
		synctest.Wait()
		for range 2 {
			if err := listener.Close(); !errors.Is(err, listenerErr) {
				t.Fatalf("Close returned %v; want %v", err, listenerErr)
			}
		}
		if res := <-waiting; res.conn != nil || !errors.Is(res.err, net.ErrClosed) {
			t.Fatalf("waiting Accept returned %+v; want net.ErrClosed", res)
		}
		if closeCalls != 1 {
			t.Fatalf("underlying listener closed %d times", closeCalls)
		}
	})
}

func TestHTTPShutdownWhileAtCapacity(t *testing.T) {
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	active := make(chan struct{})
	finish := make(chan struct{})
	finishHandler := sync.OnceFunc(func() { close(finish) })
	defer finishHandler()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(active)
		<-finish
		w.WriteHeader(http.StatusNoContent)
	})}
	defer server.Close()
	served := make(chan error, 1)
	go func() { served <- server.Serve(Wrap(raw, 1)) }()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+raw.Addr().String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	status := make(chan int, 1)
	go func() {
		response, err := client.Do(request)
		if err != nil {
			status <- 0
			return
		}
		response.Body.Close()
		status <- response.StatusCode
	}()
	select {
	case <-active:
	case <-ctx.Done():
		t.Fatal("handler never accepted the first connection")
	}
	shutdown := make(chan error, 1)
	go func() { shutdown <- server.Shutdown(ctx) }()
	select {
	case err := <-served:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("Serve returned %v; want http.ErrServerClosed", err)
		}
	case <-ctx.Done():
		t.Fatal("Serve could not return while the sole permit was held")
	}
	// The handler is still active: graceful Shutdown should keep it alive.
	select {
	case err := <-shutdown:
		t.Fatalf("Shutdown completed before the handler finished: %v", err)
	default:
	}
	finishHandler()
	if err := <-shutdown; err != nil {
		t.Fatal(err)
	}
	if code := <-status; code != http.StatusNoContent {
		t.Fatalf("active handler returned %d; want 204", code)
	}
}
