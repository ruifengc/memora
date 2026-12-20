package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ruifengc/aether-go/adapters"
	"github.com/ruifengc/memora/internal/server"
	"github.com/ruifengc/memora/internal/store"
	"github.com/ruifengc/memora/internal/summary"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(logger); err != nil {
		logger.Error("memora stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	address := flag.String("listen", "127.0.0.1:8787", "HTTP listen address")
	database := flag.String("db", "", "SQLite file (default: user configuration directory)")
	developer := flag.Bool("dev", false, "enable additional inspection and maintenance endpoints")
	flag.Parse()
	if flag.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	token := os.Getenv("MEMORA_TOKEN")
	host, _, err := net.SplitHostPort(*address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); token == "" && host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("set MEMORA_TOKEN to listen beyond loopback")
	}
	path := *database
	if path == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		path = filepath.Join(dir, "memora", "memora.db")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := store.Open(ctx, path)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()

	modelName, baseURL := os.Getenv("MEMORA_LLM_MODEL"), os.Getenv("MEMORA_LLM_BASE_URL")
	var worker *summary.Worker
	var organizer server.Organizer
	if modelName != "" || baseURL != "" {
		if modelName == "" || baseURL == "" {
			return errors.New("set both MEMORA_LLM_MODEL and MEMORA_LLM_BASE_URL")
		}
		model, err := adapters.NewOpenAI(adapters.OpenAISettings{
			Model: modelName, BaseURL: baseURL, APIKey: os.Getenv("MEMORA_LLM_API_KEY"),
			Provider: os.Getenv("MEMORA_LLM_PROVIDER"), DisableTools: true, MaxTokens: 2400,
		})
		if err != nil {
			return err
		}
		worker, err = summary.New(db, model, logger)
		if err != nil {
			model.Close()
			return err
		}
		defer worker.Close()
		organizer = worker
	}

	listener, err := net.Listen("tcp", *address)
	if err != nil {
		return err
	}
	newHandler := server.New
	if *developer {
		newHandler = server.NewDeveloper
	}
	httpServer := &http.Server{
		Handler:           newHandler(db, token, logger, organizer),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}
	httpDone := make(chan error, 1)
	go func() { httpDone <- httpServer.Serve(listener) }()
	workerDone := make(chan struct{})
	if worker == nil {
		close(workerDone)
	} else {
		go func() { defer close(workerDone); worker.Run(ctx) }()
	}
	logger.Info("memora listening", "address", listener.Addr().String(), "auto_context", worker != nil, "developer", *developer)
	select {
	case err := <-httpDone:
		stop()
		<-workerDone
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		defer func() { <-workerDone }()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := httpServer.Shutdown(shutdown)
		if err != nil {
			httpServer.Close()
		}
		<-httpDone
		return err
	}
}
