package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aurora-develop/GPT2api/internal/config"
)

func TestServerConfig(t *testing.T) {
	srv, err := newServer(&config.Config{ServerHost: "::1", ServerPort: "8080"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if srv.Addr != "[::1]:8080" || srv.TLSConfig != nil || srv.WriteTimeout != 0 {
		t.Fatal("unexpected plain HTTP configuration")
	}
	for _, cfg := range []config.Config{{TLSCert: "cert"}, {TLSKey: "key"}, {TLSCert: "missing.crt", TLSKey: "missing.key"}} {
		if _, err := newServer(&cfg, nil); err == nil {
			t.Error("invalid TLS configuration accepted")
		}
	}
}

func TestServeListenerFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	if err := serve(t.Context(), &http.Server{}, ln, nil); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("serve error: %v", err)
	}
}

func TestShutdownDrainsSSE(t *testing.T) {
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			draining := make(chan struct{})
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: start\n\n")
				w.(http.Flusher).Flush()
				select {
				case <-draining:
					io.WriteString(w, "data: [DONE]\n\n")
				case <-r.Context().Done():
				}
			})
			srv, err := newServer(&config.Config{ServerHost: "127.0.0.1", ServerPort: "0"}, handler)
			if err != nil {
				t.Fatal(err)
			}
			srv.RegisterOnShutdown(func() { close(draining) })
			client := &http.Client{}
			if scheme == "https" {
				fixture := httptest.NewTLSServer(nil)
				defer fixture.Close()
				srv.TLSConfig = fixture.TLS.Clone()
				client = fixture.Client()
			}
			client.Timeout = 5 * time.Second
			ln, err := net.Listen("tcp", srv.Addr)
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			done := make(chan error, 1)
			go func() { done <- serve(ctx, srv, ln, nil) }()
			resp, err := client.Get(scheme + "://" + ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			r := bufio.NewReader(resp.Body)
			if line, err := r.ReadString('\n'); err != nil || line != "data: start\n" {
				t.Fatalf("first line: %q, %v", line, err)
			}
			stop()
			if tail, err := io.ReadAll(r); err != nil || string(tail) != "\ndata: [DONE]\n\n" {
				t.Fatalf("tail: %q, %v", tail, err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("shutdown timed out")
			}
		})
	}
}
