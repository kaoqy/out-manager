package main

import (
	"context"
	"encoding/base64"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"egressmgr/internal/core"
	"egressmgr/internal/web"
)

func main() {
	port := env("EGRESS_PORT", "8080")
	if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		log.Fatal("EGRESS_PORT must be 1..65535")
	}
	if v := strings.TrimRight(os.Getenv("EGRESS_PUBLIC_URL"), "/"); v != "" {
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || strings.ContainsAny(v, "\"'`$\\ \t\r\n") {
			log.Fatal("EGRESS_PUBLIC_URL must be a plain absolute http(s) base URL without path, query, credentials or shell metacharacters")
		}
	}
	if host := strings.Trim(strings.TrimSpace(os.Getenv("EGRESS_MAPPING_HOST")), "[]"); host != "" {
		if net.ParseIP(host) == nil && strings.ContainsAny(host, ":/ \t\r\n") {
			log.Fatal("EGRESS_MAPPING_HOST must be a bare hostname or IP address without port or scheme")
		}
	}
	if bind := strings.TrimSpace(os.Getenv("EGRESS_MAP_BIND")); bind != "" && net.ParseIP(strings.Trim(bind, "[]")) == nil {
		log.Fatal("EGRESS_MAP_BIND must be an IP address (for example 0.0.0.0, :: or 127.0.0.1)")
	}
	password := os.Getenv("EGRESS_ADMIN_PASSWORD")
	if password == "" {
		if encoded := os.Getenv("EGRESS_ADMIN_PASSWORD_B64"); encoded != "" {
			raw, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				log.Fatal("invalid EGRESS_ADMIN_PASSWORD_B64")
			}
			password = string(raw)
		}
	}
	if os.Getenv("EGRESS_ADMIN_USER") == "" {
		log.Fatal("EGRESS_ADMIN_USER is required")
	}
	store, err := core.OpenStore(env("EGRESS_DATA", "/var/lib/egress-manager/state.json"), os.Getenv("EGRESS_ADMIN_USER"), password)
	if err != nil {
		log.Fatal(err)
	}
	ui := web.New(store)
	defer ui.Close()

	addr := env("EGRESS_LISTEN", ":"+port)
	srv := &http.Server{
		Addr:              addr,
		Handler:           ui.Handler(),
		ReadHeaderTimeout: 8 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      0,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	go func() {
		log.Printf("egress manager listening on %s", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("http server: %v", err)
		}
	}()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
