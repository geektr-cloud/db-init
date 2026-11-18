package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Environ(), dbenvBinary); err != nil {
		fmt.Fprintln(os.Stderr, "pg-init:", err)
		os.Exit(1)
	}
}
