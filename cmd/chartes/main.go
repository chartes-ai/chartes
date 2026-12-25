package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"chartes/internal/mcp"
	"chartes/internal/server"
	"chartes/internal/store"
	csync "chartes/internal/sync"
)

const Version = "0.1.5"

// Commit is the short build commit, set by release builds with
// -ldflags "-X main.Commit=<sha>". Empty for a plain go build.
var Commit = ""

func versionLine() string {
	if c := strings.TrimSpace(Commit); c != "" {
		if len(c) > 7 {
			c = c[:7]
		}
		return fmt.Sprintf("chartes %s (%s)", Version, c)
	}
	return "chartes " + Version
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}
	switch os.Args[1] {
	case "serve":
		os.Exit(cmdServe(os.Args[2:]))
	case "mcp":
		os.Exit(cmdMCP(os.Args[2:]))
	case "version", "-v", "--version":
		fmt.Println(versionLine())
		os.Exit(0)
	default:
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Println("Chartes — Open-Source, Vendor-Agnostic AI Deliverables & MCP Workspace (https://chartes.ai)")
	fmt.Println()
	fmt.Println("Usage:")
	fmt.Println("  chartes serve [--listen 0.0.0.0:4200] [--public-url http://localhost:4200] [--data ./data] [--token-file path] [--demo] [--demo-readonly]")
	fmt.Println("  chartes mcp   [--url http://localhost:4200] [--token-file path]")
	fmt.Println("  chartes version")
}

func readToken(envName, path string) string {
	if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
		return v
	}
	if path != "" {
		if b, err := os.ReadFile(path); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

// isPlaceholderToken reports whether tok is one of the example values printed
// in the README, the deploy guides or docker-compose.yml. A server protected
// by a published string is not protected.
func isPlaceholderToken(tok string) bool {
	t := strings.ToLower(strings.TrimSpace(tok))
	switch t {
	case "admin-only-secret", "your-token", "changeme", "secret", "token", "password":
		return true
	}
	return strings.HasPrefix(t, "replace-with") || strings.HasPrefix(t, "change-me")
}

func envBool(name string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	return v == "1" || v == "true" || v == "yes"
}

func cmdServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	defaultPub := strings.TrimSpace(os.Getenv("PUBLIC_URL"))
	pubConfigured := defaultPub != ""
	if defaultPub == "" {
		defaultPub = "http://localhost:4200"
	}
	listen := fs.String("listen", "0.0.0.0:4200", "listen address")
	publicURL := fs.String("public-url", defaultPub, "public base URL returned in MCP/API links")
	dataDir := fs.String("data", "./data", "persistent artifact store directory")
	tokenFile := fs.String("token-file", "", "path to file containing write/MCP access token")
	demo := fs.Bool("demo", envBool("CHARTES_DEMO"), "seed showcase demo deliverables when data directory is empty")
	demoRO := fs.Bool("demo-readonly", envBool("CHARTES_DEMO_READONLY"), "run as a public read-only demo (auto-seeds showcase, blocks anonymous writes)")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	fs.Visit(func(f *flag.Flag) {
		if f.Name == "public-url" && strings.TrimSpace(*publicURL) != "" {
			pubConfigured = true
		}
	})
	if !pubConfigured {
		// No PUBLIC_URL: default to this machine on the port we listen on.
		*publicURL = "http://localhost:4200"
		if _, port, err := net.SplitHostPort(*listen); err == nil && port != "" {
			*publicURL = "http://localhost:" + port
		}
	}

	st, err := store.New(*dataDir)
	if err != nil {
		log.Fatalf("init store: %v", err)
	}
	tok := readToken("CHARTES_TOKEN", *tokenFile)
	if isPlaceholderToken(tok) {
		fmt.Fprintf(os.Stderr, "chartes: CHARTES_TOKEN is still a placeholder from the docs (%q).\nSet it to a long random value, for example: openssl rand -hex 24\n", tok)
		return 1
	}
	exp := csync.NewExporter(csync.ConfigFromEnv())
	srv := server.New(st, exp, tok, *publicURL)
	srv.SetBuildInfo(Version, Commit)
	srv.SetPublicURLAuto(!pubConfigured)
	if tok == "" && srv.PrivateMode() {
		log.Printf("warning: Private mode is on but no CHARTES_TOKEN is set. Every view, export and MCP call now needs an API key or SSO sign-in. Set CHARTES_TOKEN to sign in as the owner.")
	}
	if *demoRO {
		srv.SetDemoReadOnly(true)
	}
	if *demo || *demoRO {
		srv.SeedDemoIfEmpty()
	}

	httpSrv := &http.Server{
		Addr:              *listen,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	srv.StartRefreshLoop(ctx)
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	log.Printf("%s listening on %s (public=%s, data=%s, auth=%v, demo=%v, demo_readonly=%v)", versionLine(), *listen, *publicURL, *dataDir, tok != "", *demo || *demoRO, *demoRO)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("listen: %v", err)
	}
	return 0
}

func cmdMCP(args []string) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	baseURL := fs.String("url", "http://localhost:4200", "Chartes HTTP base URL")
	tokenFile := fs.String("token-file", "", "path to file containing write/MCP access token")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	tok := readToken("CHARTES_TOKEN", *tokenFile)
	if err := mcp.ServeStdioProxy(context.Background(), *baseURL, tok, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "mcp proxy error: %v\n", err)
		return 1
	}
	return 0
}
