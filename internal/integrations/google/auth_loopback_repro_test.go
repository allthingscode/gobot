//nolint:testpackage // Reproductions call the unexported waitForAuthCode.
package google

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

type authResult struct {
	code string
	err  error
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("unexpected listener address %T", l.Addr())
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr.Port
}

func startWaitForAuthCode(port int) <-chan authResult {
	done := make(chan authResult, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- authResult{err: fmt.Errorf("waitForAuthCode panicked: %v", r)}
			}
		}()
		code, err := waitForAuthCode(port, "expected")
		done <- authResult{code: code, err: err}
	}()
	return done
}

// dialLoopback retries until waitForAuthCode is listening.
func dialLoopback(t *testing.T, port int) net.Conn {
	t.Helper()
	var d net.Dialer
	for range 200 {
		conn, err := d.DialContext(t.Context(), "tcp", fmt.Sprintf("localhost:%d", port))
		if err == nil {
			return conn
		}
		time.Sleep(10 * time.Millisecond) //timing:ok bounded retry while the listener starts
	}
	t.Fatalf("loopback server on port %d never listened", port)
	return nil
}

// dialLoopbackOrDone dials like dialLoopback but returns the result instead
// when waitForAuthCode ends before it starts listening.
func dialLoopbackOrDone(t *testing.T, port int, done <-chan authResult) (net.Conn, authResult) {
	t.Helper()
	var d net.Dialer
	for range 200 {
		select {
		case got := <-done:
			return nil, got
		default:
		}
		conn, err := d.DialContext(t.Context(), "tcp", fmt.Sprintf("localhost:%d", port))
		if err == nil {
			return conn, authResult{}
		}
		time.Sleep(10 * time.Millisecond) //timing:ok bounded retry while the listener starts
	}
	t.Fatalf("loopback server on port %d never listened", port)
	return nil, authResult{}
}

func sendCallback(t *testing.T, conn net.Conn, query string) (*http.Response, error) {
	t.Helper()
	return sendLoopbackRequest(t, conn, "/?"+query)
}

func sendLoopbackRequest(t *testing.T, conn net.Conn, path string) (*http.Response, error) {
	t.Helper()
	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: localhost\r\n\r\n", path); err != nil {
		return nil, fmt.Errorf("write callback: %w", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return nil, fmt.Errorf("read callback response: %w", err)
	}
	_ = resp.Body.Close()
	return resp, nil
}

func callbackOnce(t *testing.T, query string) authResult {
	t.Helper()
	port := freeLoopbackPort(t)
	done := startWaitForAuthCode(port)
	conn, early := dialLoopbackOrDone(t, port, done)
	if conn == nil {
		return early
	}
	defer func() { _ = conn.Close() }()
	if _, err := sendCallback(t, conn, query); err != nil {
		t.Fatal(err)
	}
	return <-done
}

func TestLoopbackReproRepeatedCallDoesNotPanic(t *testing.T) {
	t.Parallel()
	if got := callbackOnce(t, "code=first&state=expected"); got.err != nil {
		t.Fatal(got.err)
	}
	if got := callbackOnce(t, "code=second&state=expected"); got.err != nil {
		t.Fatalf("second waitForAuthCode in one process failed (DefaultServeMux registration): %v", got.err)
	}
}

func TestLoopbackReproSecondRequestDoesNotBlock(t *testing.T) {
	t.Parallel()
	port := freeLoopbackPort(t)
	done := startWaitForAuthCode(port)
	conn := dialLoopback(t, port)
	defer func() { _ = conn.Close() }()
	if _, err := sendCallback(t, conn, "code=first&state=expected"); err != nil {
		t.Fatal(err)
	}
	<-done
	// A second callback (retry, favicon, double click) on the kept-alive
	// connection must be answered or refused, never left hanging. The
	// deadline bounds liveness only; it is not a timing assertion.
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, err := sendCallback(t, conn, "code=second&state=expected")
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		t.Fatalf("second callback handler blocked on an unbuffered channel after waitForAuthCode returned: %v", err)
	}
}

func TestLoopbackReproRejectsMissingState(t *testing.T) {
	t.Parallel()
	port := freeLoopbackPort(t)
	done := startWaitForAuthCode(port)
	conn := dialLoopback(t, port)
	defer func() { _ = conn.Close() }()
	for _, query := range []string{"code=injected", "code=injected&state=wrong&error=access_denied"} {
		resp, err := sendCallback(t, conn, query)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("query %q: got status %d", query, resp.StatusCode)
		}
	}
	assertValidCallback(t, conn, done)
}

func assertValidCallback(t *testing.T, conn net.Conn, done <-chan authResult) {
	t.Helper()
	resp, err := sendCallback(t, conn, "code=valid&state=expected")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid callback: got status %d", resp.StatusCode)
	}
	got := <-done
	if got.err != nil || got.code != "valid" {
		t.Fatalf("valid callback: got code %q, error %v", got.code, got.err)
	}
}

func TestLoopbackFaviconDoesNotAbort(t *testing.T) {
	t.Parallel()
	port := freeLoopbackPort(t)
	done := startWaitForAuthCode(port)
	conn := dialLoopback(t, port)
	defer func() { _ = conn.Close() }()
	resp, err := sendLoopbackRequest(t, conn, "/favicon.ico")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("favicon: got status %d", resp.StatusCode)
	}
	assertValidCallback(t, conn, done)
}

func TestLoopbackReproReportsAccessDenied(t *testing.T) {
	t.Parallel()
	got := callbackOnce(t, "error=access_denied&state=expected")
	if got.err == nil || !strings.Contains(got.err.Error(), "access_denied") {
		t.Fatalf("access_denied callback not reported explicitly: %v", got.err)
	}
}
