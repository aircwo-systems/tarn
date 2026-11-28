package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aircwo-systems/tarn/pkg/types"
)

func isBindPermissionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "operation not permitted") || strings.Contains(msg, "permission denied")
}

func mustListenLocalhost(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		if isBindPermissionError(err) {
			t.Skipf("skipping test: local listen unavailable in this environment: %v", err)
		}
		t.Fatalf("listen failed: %v", err)
	}
	return listener
}

func TestInvokerInvoke(t *testing.T) {
	listener := mustListenLocalhost(t)
	defer func() { _ = listener.Close() }()

	port := fmt.Sprintf("%d", listener.Addr().(*net.TCPAddr).Port)

	mux := http.NewServeMux()
	mux.HandleFunc(rieInvokePath, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = fmt.Fprintf(w, `{"received":%s}`, string(body))
	})

	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()

	time.Sleep(50 * time.Millisecond)

	inv := NewInvoker()

	input := &types.InvokeInput{
		FunctionName: "test-func",
		Payload:      []byte(`{"key":"value"}`),
	}

	output, err := inv.Invoke(context.Background(), port, input)
	if err != nil {
		t.Fatalf("invoke failed: %v", err)
	}

	if output.StatusCode != 200 {
		t.Fatalf("expected status 200, got %d", output.StatusCode)
	}

	expected := `{"received":{"key":"value"}}`
	if string(output.Payload) != expected {
		t.Fatalf("expected payload %q, got %q", expected, string(output.Payload))
	}
}

func TestInvokerInvokeWithFunctionError(t *testing.T) {
	listener := mustListenLocalhost(t)
	defer func() { _ = listener.Close() }()

	port := fmt.Sprintf("%d", listener.Addr().(*net.TCPAddr).Port)

	mux := http.NewServeMux()
	mux.HandleFunc(rieInvokePath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Amz-Function-Error", "Unhandled")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = fmt.Fprint(w, `{"errorMessage":"something broke","errorType":"Error"}`)
	})

	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()

	time.Sleep(50 * time.Millisecond)

	inv := NewInvoker()
	input := &types.InvokeInput{FunctionName: "err-func", Payload: []byte(`{}`)}

	output, err := inv.Invoke(context.Background(), port, input)
	if err != nil {
		t.Fatalf("invoke failed: %v", err)
	}
	if output.FunctionError != "Unhandled" {
		t.Fatalf("expected FunctionError 'Unhandled', got %q", output.FunctionError)
	}
}

func TestInvokerRIEErrorResponses(t *testing.T) {
	for _, tc := range []struct {
		name, payload, header, wantError string
	}{
		{"node throw", `{"errorType":"Error","errorMessage":"PDF failed","trace":["Error: PDF failed"]}`, "", "Unhandled"},
		{"python throw", `{"errorType":"ValueError","errorMessage":"PDF failed","stackTrace":[["index.py",1,"handler","raise ValueError()"]]}`, "", "Unhandled"},
		{"empty trace", `{"errorType":"Error","errorMessage":"","trace":[]}`, "", "Unhandled"},
		{"explicit header", `{"errorMessage":"failed"}`, "Handled", "Handled"},
		{"header takes precedence", `{"errorType":"Error","errorMessage":"failed","trace":[]}`, "Handled", "Handled"},
		{"successful error fields", `{"errorType":"Error","errorMessage":"ordinary data"}`, "", ""},
		{"nested error", `{"result":{"errorType":"Error","errorMessage":"ordinary data","trace":[]}}`, "", ""},
		{"trace is null", `{"errorType":"Error","errorMessage":"ordinary data","trace":null}`, "", ""},
		{"trace is string", `{"errorType":"Error","errorMessage":"ordinary data","trace":"data"}`, "", ""},
		{"missing message", `{"errorType":"Error","trace":[]}`, "", ""},
		{"null message", `{"errorType":"Error","errorMessage":null,"trace":[]}`, "", ""},
		{"empty type", `{"errorType":"","errorMessage":"data","trace":[]}`, "", ""},
		{"array", `[{"errorType":"Error","errorMessage":"data","trace":[]}]`, "", ""},
		{"not json", `Error: failed`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.header != "" {
					w.Header().Set("X-Amz-Function-Error", tc.header)
				}
				_, _ = io.WriteString(w, tc.payload)
			}))
			defer server.Close()
			_, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			output, err := NewInvoker().Invoke(context.Background(), port, &types.InvokeInput{FunctionName: "pdf"})
			if err != nil {
				t.Fatal(err)
			}
			if output.StatusCode != http.StatusOK || output.FunctionError != tc.wantError || string(output.Payload) != tc.payload {
				t.Fatalf("status=%d FunctionError=%q payload=%s; want status=200 FunctionError=%q and unchanged payload", output.StatusCode, output.FunctionError, output.Payload, tc.wantError)
			}
		})
	}
}

func TestInvokerTimeout(t *testing.T) {
	listener := mustListenLocalhost(t)
	defer func() { _ = listener.Close() }()

	port := fmt.Sprintf("%d", listener.Addr().(*net.TCPAddr).Port)

	mux := http.NewServeMux()
	mux.HandleFunc(rieInvokePath, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(5 * time.Second)
		w.WriteHeader(200)
		_, _ = fmt.Fprint(w, `{"result":"too slow"}`)
	})

	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()

	time.Sleep(50 * time.Millisecond)

	inv := NewInvoker()
	input := &types.InvokeInput{FunctionName: "slow-func", Payload: []byte(`{}`)}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	output, err := inv.Invoke(ctx, port, input)
	if err != nil {
		t.Fatalf("expected timeout to be handled gracefully, got error: %v", err)
	}
	if output.FunctionError != "Unhandled" {
		t.Fatalf("expected FunctionError 'Unhandled' for timeout, got %q", output.FunctionError)
	}
}

func TestWaitForReady(t *testing.T) {
	inv := NewInvoker()

	// Start an HTTP server with a delay to simulate container startup
	listener := mustListenLocalhost(t)
	port := fmt.Sprintf("%d", listener.Addr().(*net.TCPAddr).Port)
	_ = listener.Close() // close — will reopen after delay

	go func() {
		time.Sleep(300 * time.Millisecond)

		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%s", port))
		if err != nil {
			return
		}
		srv := &http.Server{Handler: http.NotFoundHandler()}
		_ = srv.Serve(l)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := inv.WaitForReady(ctx, port)
	if err != nil {
		t.Fatalf("expected WaitForReady to succeed, got: %v", err)
	}
}

// Docker's published port accepts TCP and closes it while the RIE is not yet
// listening. That must not count as ready.
func TestWaitForReadyIgnoresAcceptThenCloseProxy(t *testing.T) {
	listener := mustListenLocalhost(t)
	defer func() { _ = listener.Close() }()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	if err := NewInvoker().WaitForReady(ctx, fmt.Sprintf("%d", listener.Addr().(*net.TCPAddr).Port)); err == nil {
		t.Fatal("accept-then-close listener reported ready")
	}
}

func TestWaitForReadyTimeout(t *testing.T) {
	inv := NewInvoker()

	// Use a port that will never open
	port := "19999"

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	err := inv.WaitForReady(ctx, port)
	if err == nil {
		t.Fatal("expected WaitForReady to fail with timeout")
	}
}

func TestInvokerEmptyPayload(t *testing.T) {
	listener := mustListenLocalhost(t)
	defer func() { _ = listener.Close() }()

	port := fmt.Sprintf("%d", listener.Addr().(*net.TCPAddr).Port)

	mux := http.NewServeMux()
	mux.HandleFunc(rieInvokePath, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		// Echo back what was received
		_, _ = fmt.Fprintf(w, `{"received":%s}`, string(body))
	})

	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()

	time.Sleep(50 * time.Millisecond)

	inv := NewInvoker()

	// Invoke with nil payload — should default to {}
	input := &types.InvokeInput{
		FunctionName: "test-func",
		Payload:      nil,
	}

	output, err := inv.Invoke(context.Background(), port, input)
	if err != nil {
		t.Fatalf("invoke failed: %v", err)
	}

	expected := `{"received":{}}`
	if string(output.Payload) != expected {
		t.Fatalf("expected payload %q, got %q", expected, string(output.Payload))
	}
}

// The RIE turns X-Amz-Client-Context into the function's context.clientContext.
func TestInvokerSendsClientContext(t *testing.T) {
	for _, cc := range []string{"", "eyJjdXN0b20iOnt9fQ=="} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, set := r.Header["X-Amz-Client-Context"]
			_, _ = fmt.Fprintf(w, `{"set":%t,"value":%q}`, set, r.Header.Get("X-Amz-Client-Context"))
		}))
		_, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		out, err := NewInvoker().Invoke(context.Background(), port, &types.InvokeInput{FunctionName: "fn", ClientContext: cc})
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf(`{"set":%t,"value":%q}`, cc != "", cc)
		if string(out.Payload) != want {
			t.Fatalf("client context %q: got %s", cc, out.Payload)
		}
	}
}
