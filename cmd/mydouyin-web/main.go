// Command mydouyin-web serves the browser client and its private core on one port.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"douyin/internal/core"
	"douyin/internal/netproxy"
	"douyin/internal/webclient"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	addr := os.Getenv("MYDOUYIN_WEB_ADDR")
	if addr == "" {
		addr = "0.0.0.0:8080"
	}
	data := os.Getenv("MYDOUYIN_DATA_DIR")
	if data == "" {
		data = "/data"
	}
	proxy := os.Getenv("MYDOUYIN_PROXY")
	if _, err := netproxy.Parse(proxy); err != nil {
		return errors.New("invalid MYDOUYIN_PROXY: expected an HTTP(S) or SOCKS5 URL")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	engine, err := core.Start(data, filepath.Join(data, "cache"), core.Config{
		DeviceName: "MyDouyin Web", SystemProxy: proxy, EnableRemoteWeb: false,
	})
	if err != nil {
		return fmt.Errorf("start core: %w", err)
	}
	defer engine.Close()
	password := os.Getenv("MYDOUYIN_WEB_PASSWORD")
	if password == "" {
		log.Print("未设置 MYDOUYIN_WEB_PASSWORD，所有可访问此端口的设备都能使用账号和修改设置。请仅在可信内网使用。")
	}
	server := &http.Server{
		Handler:           webclient.New(engine.Info(), password),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(ln) }()
	log.Printf("MyDouyin Web listening on %s", ln.Addr())
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
		deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(deadline); err != nil {
			server.Close()
			return err
		}
		return nil
	}
}
