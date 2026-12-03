package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"turnpost/internal/board"
	"turnpost/internal/embedding"
	"turnpost/internal/llamaclient"
	"turnpost/internal/mcpserver"
	"turnpost/internal/viewer"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "turnpost:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 1 || (len(args) == 1 && args[0] != "backfill") {
		return errors.New("usage: turnpost [backfill]")
	}

	configDir, err := os.UserConfigDir()
	if err != nil {
		return fmt.Errorf("find configuration directory: %w", err)
	}
	sharedConfig := filepath.Join(configDir, "llama-embeddings")
	databasePath := envOr("TURNPOST_DB_PATH", "turnpost.sqlite")
	if databasePath == "" {
		return errors.New("TURNPOST_DB_PATH must not be empty")
	}
	keyPath := envOr("TURNPOST_EMBEDDING_API_KEY_FILE", filepath.Join(sharedConfig, "api-key"))
	key, err := os.ReadFile(keyPath)
	if err != nil {
		return fmt.Errorf("read embedding API key: %w", err)
	}
	apiKey := strings.TrimSpace(string(key))
	client := &http.Client{Timeout: 2 * time.Minute}
	var model embedding.Model
	if endpoint, configured := os.LookupEnv("TURNPOST_EMBEDDING_URL"); configured {
		model, err = llamaclient.New(endpoint, apiKey, client)
	} else {
		endpointFile := envOr("TURNPOST_EMBEDDING_ENDPOINT_FILE", filepath.Join(sharedConfig, "endpoint"))
		model, err = llamaclient.NewFromEndpointFile(endpointFile, apiKey, client)
	}
	if err != nil {
		return fmt.Errorf("configure embedding service: %w", err)
	}
	embedder := embedding.New(model)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(args) == 1 {
		if err := board.Backfill(ctx, databasePath, embedder); err != nil {
			return fmt.Errorf("backfill board: %w", err)
		}
		fmt.Println("Backfill complete.")
		return nil
	}

	host := envOr("TURNPOST_HOST", "127.0.0.1")
	if strings.TrimSpace(host) == "" {
		return errors.New("TURNPOST_HOST must not be blank")
	}
	port := envOr("TURNPOST_PORT", "3000")
	if !validPort(port) {
		return errors.New("TURNPOST_PORT must be an integer from 0 through 65535")
	}
	store, err := board.Open(databasePath, embedder)
	if err != nil {
		return fmt.Errorf("open board: %w", err)
	}
	defer store.Close()

	listener, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer listener.Close()
	handler, err := mcpserver.New(ctx, store, listener.Addr())
	if err != nil {
		return fmt.Errorf("create MCP handler: %w", err)
	}
	servers := []endpoint{newEndpoint(listener, handler)}
	if port := os.Getenv("TURNPOST_VIEWER_PORT"); port != "" {
		if !validPort(port) {
			return errors.New("TURNPOST_VIEWER_PORT must be an integer from 0 through 65535")
		}
		ui, err := viewer.New(store, os.Getenv("TURNPOST_VIEWER_HOSTNAME"))
		if err != nil {
			return err
		}
		local, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", port))
		if err != nil {
			return fmt.Errorf("listen for viewer: %w", err)
		}
		defer local.Close()
		servers = append(servers, newEndpoint(local, ui))
		fmt.Printf("Turnpost viewer at http://%s/\n", local.Addr())
	}
	fmt.Printf("Turnpost listening at http://%s/mcp\n", listener.Addr())
	return serve(ctx, servers)
}

type endpoint struct {
	listener net.Listener
	server   *http.Server
}

func newEndpoint(listener net.Listener, handler http.Handler) endpoint {
	return endpoint{listener, &http.Server{
		Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
	}}
}

func serve(ctx context.Context, servers []endpoint) error {
	serveErr := make(chan error, len(servers))
	for _, e := range servers {
		go func() { serveErr <- e.server.Serve(e.listener) }()
	}
	var err error
	select {
	case err = <-serveErr:
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, e := range servers {
		if shutdownErr := e.server.Shutdown(shutdownCtx); shutdownErr != nil {
			e.server.Close()
			err = errors.Join(err, shutdownErr)
		}
	}
	return err
}

func envOr(name, fallback string) string {
	if value, ok := os.LookupEnv(name); ok {
		return value
	}
	return fallback
}

func validPort(port string) bool {
	if port == "" {
		return false
	}
	for _, c := range port {
		if c < '0' || c > '9' {
			return false
		}
	}
	_, err := strconv.ParseUint(port, 10, 16)
	return err == nil
}
