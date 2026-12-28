package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aurora-develop/GPT2api/internal/bootstrap"
	"github.com/aurora-develop/GPT2api/internal/config"

	"github.com/cloudflare/tableflip"
)

func main() {
	if err := run(); err != nil {
		slog.Error("GPT2api server failed", "error", err)
		os.Exit(1)
	}
}

func run() error {
	app, err := bootstrap.Init()
	if err != nil {
		return err
	}
	defer app.Cleanup()
	srv, err := newServer(app.Config, app.Router)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Windows 使用普通 TCP 监听；其他初始化错误必须上报，避免丢失继承的端口。
	upg, err := tableflip.New(tableflip.Options{})
	if err != nil && !errors.Is(err, tableflip.ErrNotSupported) {
		return err
	}
	listen := net.Listen
	if upg != nil {
		defer upg.Stop()
		listen = upg.Listen
	}
	ln, err := listen("tcp", srv.Addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", srv.Addr, err)
	}
	return serve(ctx, srv, ln, upg)
}

func newServer(cfg *config.Config, handler http.Handler) (*http.Server, error) {
	srv := &http.Server{
		Addr:              net.JoinHostPort(cfg.ServerHost, cfg.ServerPort),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		WriteTimeout:      0, // SSE 长连接由请求上下文控制。
	}
	if cfg.TLSCert == "" && cfg.TLSKey == "" {
		return srv, nil
	}
	if cfg.TLSCert == "" || cfg.TLSKey == "" {
		return nil, errors.New("TLS_CERT and TLS_KEY must be set together")
	}
	// 在向旧进程报告 Ready 之前验证证书。
	cert, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
	if err != nil {
		return nil, fmt.Errorf("load TLS certificate: %w", err)
	}
	srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}}
	return srv, nil
}

// 等到 net/http 完成初始化并首次调用 Accept，再通知旧进程交接。
type readyListener struct {
	net.Listener
	ready chan struct{}
}

func (l *readyListener) Accept() (net.Conn, error) {
	if l.ready != nil {
		close(l.ready)
		l.ready = nil
	}
	return l.Listener.Accept()
}

func serve(ctx context.Context, srv *http.Server, ln net.Listener, upg *tableflip.Upgrader) error {
	ready := make(chan struct{})
	listener := &readyListener{Listener: ln, ready: ready}
	useTLS := srv.TLSConfig != nil
	serveErr := make(chan error, 1)
	go func() {
		if useTLS {
			serveErr <- srv.ServeTLS(listener, "", "")
		} else {
			serveErr <- srv.Serve(listener)
		}
	}()
	select {
	case err := <-serveErr:
		return err
	case <-ready:
	}
	var exit <-chan struct{}
	if upg != nil {
		if err := upg.Ready(); err != nil {
			srv.Close()
			return fmt.Errorf("signal readiness: %w", err)
		}
		exit = upg.Exit()
		reload := make(chan os.Signal, 1)
		signal.Notify(reload, syscall.SIGHUP)
		defer signal.Stop(reload)
		go func() {
			for {
				select {
				case <-exit:
					return
				case <-ctx.Done():
					return
				case <-reload:
					if err := upg.Upgrade(); err != nil {
						slog.Error("Hot restart failed", "error", err)
					}
				}
			}
		}()
	}
	slog.Info("GPT2api listening", "address", ln.Addr(), "tls", useTLS, "pid", os.Getpid())
	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		if upg != nil {
			upg.Stop()
		}
	case <-exit:
	}
	drain, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := srv.Shutdown(drain); err != nil {
		srv.Close()
		return fmt.Errorf("drain requests: %w", err)
	}
	return nil
}
