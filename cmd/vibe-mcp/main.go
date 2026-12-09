// Command vibe-mcp serves Mistral Vibe as an MCP server over stdio or
// streamable HTTP.
package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/LorenzFon/VibeAmp/internal/config"
	"github.com/LorenzFon/VibeAmp/internal/server"
	"github.com/LorenzFon/VibeAmp/internal/vibe"
)

var version = "dev"

func main() {
	httpFlag := flag.String("http", "", "listen address for streamable HTTP, for example :8765 (default: stdio)")
	showVersion := flag.Bool("version", false, "print the bridge version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("vibe-mcp " + version)
		return
	}

	cfg, err := config.FromEnv()
	if err != nil {
		log.Fatalf("vibe-mcp: %v", err)
	}
	runner := &vibe.Runner{
		Bin:           cfg.VibeBin,
		Workspace:     cfg.Workspace,
		Home:          cfg.VibeHome,
		StateDir:      cfg.StateDir,
		Model:         cfg.Model,
		ReadOnly:      cfg.ReadOnly,
		MaxTurns:      cfg.MaxTurns,
		TimeLimit:     cfg.TimeLimit,
		MaxConcurrent: cfg.MaxConcurrent,
	}
	srv := server.New(runner, version)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	addr := *httpFlag
	if addr == "" {
		addr = cfg.HTTPAddr
	}
	if err := checkHTTPAuth(addr, cfg.Token); err != nil {
		log.Fatalf("vibe-mcp: %v", err)
	}
	if addr == "" {
		log.Printf("vibe-mcp %s: stdio transport, workspace %s", version, cfg.Workspace)
		if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
			log.Fatalf("vibe-mcp: %v", err)
		}
		return
	}

	handler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true},
	)
	mux := newMux(cfg.Token, handler)

	httpServer := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    1 << 20,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	log.Printf("vibe-mcp %s: HTTP on %s with bearer token", version, addr)
	log.Printf("workspace %s", cfg.Workspace)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("vibe-mcp: %v", err)
	}
}

const minTokenLength = 32

// checkHTTPAuth refuses to expose a code-running service without a strong
// bearer token. Stdio mode runs as a local child and needs none.
func checkHTTPAuth(addr, token string) error {
	if addr == "" {
		return nil
	}
	token = strings.TrimSpace(token)
	switch {
	case token == "":
		return errors.New("HTTP mode requires VIBE_MCP_TOKEN; generate one with `openssl rand -hex 32`")
	case len(token) < minTokenLength:
		return fmt.Errorf("VIBE_MCP_TOKEN must be at least %d characters; generate one with `openssl rand -hex 32`", minTokenLength)
	case strings.ContainsAny(token, " \t\r\n"):
		return errors.New("VIBE_MCP_TOKEN must not contain whitespace")
	}
	return nil
}

func requireToken(token string, next http.Handler) http.Handler {
	want := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// RFC 7235: the auth scheme is case-insensitive.
		scheme, got, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") ||
			subtle.ConstantTimeCompare([]byte(got), want) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="vibe-mcp"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// newMux wires the public health check and the protected MCP endpoint.
func newMux(token string, mcpHandler http.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "ok")
	})
	mux.Handle("/mcp", requireToken(token, limitBody(mcpHandler)))
	return mux
}

const maxRequestBody = 8 << 20

// limitBody caps MCP requests so an authorized client cannot exhaust memory.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > maxRequestBody {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
		next.ServeHTTP(w, r)
	})
}
