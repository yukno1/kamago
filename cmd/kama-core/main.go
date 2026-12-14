package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"kama/internal/app"
	"kama/internal/config"
	"kama/internal/transport"
)

const Version = "0.0.1"

func main() {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	a, err := app.New(cfg, Version)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := a.Run(context.Background()); err != nil {
		if errors.Is(err, transport.ErrAlreadyRunning) {
			fmt.Fprintf(os.Stderr, "%s\n", err)
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}
