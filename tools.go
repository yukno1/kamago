//go:build tools

// Package tools pins dependencies that later migration phases will import but
// which are not yet referenced by P0 skeleton code. `go mod tidy` considers
// all build tags, so these requires survive until real code uses them.
package tools

import (
	_ "github.com/charmbracelet/bubbles"
	_ "github.com/charmbracelet/bubbletea"
	_ "github.com/charmbracelet/glamour"
	_ "github.com/charmbracelet/lipgloss"
	_ "github.com/joho/godotenv"
	_ "github.com/pelletier/go-toml/v2"
	_ "gopkg.in/natefinch/lumberjack.v2"
)
