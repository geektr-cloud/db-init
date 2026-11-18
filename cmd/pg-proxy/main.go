package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/geektr-cloud/db-init/internal/initialize"
	"github.com/geektr-cloud/db-init/internal/proxy"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	cfg, err := proxy.ParseConfig(args, os.LookupEnv, os.Stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(os.Stderr, "pg-proxy: %v\n", err)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	result, err := initialize.Run(ctx, initialize.Config{
		Upstream:           cfg.Upstream,
		ExpectedVersions:   cfg.ExpectedVersions,
		ExpectedExtensions: cfg.ExpectedExtensions,
		WaitPeriod:         cfg.WaitPeriod,
		WaitTimeout:        cfg.WaitTimeout,
		Database:           cfg.Database,
		Username:           cfg.Username,
		ROUsername:         cfg.ROUsername,
		NeedReadWrite:      cfg.FwdRW,
		NeedReadOnly:       cfg.FwdRO,
	})
	if err != nil {
		if ctx.Err() != nil {
			logger.Info("shutdown requested during initialization")
			return 0
		}
		logger.Error("initialization failed", "error", err)
		return 1
	}

	database := result.Database
	if database == "" {
		database = cfg.Database
	}

	serverConfig := proxy.ServerConfig{
		Upstream:  cfg.Upstream,
		Database:  database,
		ProbeAddr: proxy.ProbeAddr(cfg.ProbePort),
	}
	if cfg.FwdRW {
		if result.UserName == "" || result.Password == "" {
			logger.Error("initialization did not produce read-write credentials")
			return 1
		}
		serverConfig.RW = &proxy.Endpoint{
			Addr:     proxy.LoopbackAddr(cfg.Port),
			User:     result.UserName,
			Password: result.Password,
		}
	}
	if cfg.FwdRO {
		if result.RoUser == "" || result.RoPassword == "" {
			logger.Error("initialization did not produce read-only credentials")
			return 1
		}
		serverConfig.RO = &proxy.Endpoint{
			Addr:     proxy.LoopbackAddr(cfg.ROPort),
			User:     result.RoUser,
			Password: result.RoPassword,
		}
	}

	server, err := proxy.NewServer(serverConfig, logger)
	if err != nil {
		logger.Error("proxy configuration failed", "error", err)
		return 1
	}
	if err := server.Listen(); err != nil {
		logger.Error("proxy listener failed", "error", err)
		return 1
	}

	logger.Info("proxy ready",
		"database", database,
		"read_write", cfg.FwdRW,
		"read_only", cfg.FwdRO,
		"data_addresses", server.DataAddrs(),
		"probe_address", server.ProbeAddr(),
	)
	if err := server.Serve(ctx); err != nil {
		logger.Error("proxy listener failed", "error", err)
		return 1
	}
	logger.Info("proxy stopped")
	return 0
}
