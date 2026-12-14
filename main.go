package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"bskystore/internal/s3api"
	"bskystore/internal/store"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:9000", "address to listen on")
	data := flag.String("data", "./data", "folder for stored objects")
	minFree := flag.Uint64("min-free", 1<<30, "free bytes to keep in reserve, checked when each upload starts; parallel uploads can exceed it")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(*addr, *data, *minFree, log); err != nil {
		log.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func run(addr, data string, minFree uint64, log *slog.Logger) error {
	start := time.Now()
	st, err := store.Open(data, store.Options{MinFree: minFree, Log: log})
	if err != nil {
		return err
	}
	defer st.Close()

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if tcp, ok := listener.Addr().(*net.TCPAddr); ok && !tcp.IP.IsLoopback() {
		log.Warn("listening beyond localhost, and this server has no authentication")
	}
	log.Info("listening", "addr", listener.Addr().String(), "data", data, "recovery_ms", time.Since(start).Milliseconds())

	// Body timeouts are set per read and write, so large transfers are not cut off.
	server := &http.Server{
		Handler:           s3api.New(st, log),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	stop() // a second Ctrl-C quits immediately
	log.Info("shutting down; waiting for running requests")
	grace, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err = server.Shutdown(grace)
	if errors.Is(err, context.DeadlineExceeded) {
		log.Warn("some requests did not finish in time")
		return server.Close()
	}
	return err
}
