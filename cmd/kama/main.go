package main

import (
	"os"

	"kama/internal/cli"
)

// Version matches src/kama_claude/__init__.py:1 (decision D10).
const Version = "0.0.1"

func main() {
	os.Exit(cli.Main(os.Args[1:], Version))
}
