// Package cli implements the kama command-line frontend (cli/main.py in the
// Python source). All commands share the same config loading and exit-code
// conventions as the source CLI.
package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"kama/internal/config"
)

const usageText = `usage: kama [-h] [--version] {ping,chat,run,core,trace} ...

KamaClaude CLI

positional arguments:
  {ping,chat,run,core,trace}
    ping                Ping the core daemon
    chat                Start a multi-turn chat session
    run                 Run an agent task
    core                Manage the core daemon
    trace               View system trace log

options:
  -h, --help            show this help message and exit
  --version             Print version and exit
`

const coreUsageText = `usage: kama core [-h] {start,stop,status} ...

positional arguments:
  {start,stop,status}
    start               Start the daemon in the background
    stop                Stop the running daemon
    status              Show daemon status

options:
  -h, --help            show this help message and exit
`

// Main parses args and dispatches a command. It returns the process exit code;
// the cmd/kama main uses os.Exit on the result. Ctrl-C maps to 130 like the
// Python CLI's KeyboardInterrupt handler.
func Main(args []string, version string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	fs := flag.NewFlagSet("kama", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	showVersion := fs.Bool("version", false, "Print version and exit")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if *showVersion {
		fmt.Fprintln(os.Stdout, version)
		return 0
	}

	rest := fs.Args()
	if len(rest) == 0 {
		fmt.Fprint(os.Stdout, usageText)
		return 1
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	switch rest[0] {
	case "ping":
		return cmdPing(cfg, version, os.Stdout, os.Stderr)
	case "chat":
		return cmdChat(ctx, cfg, os.Stdin, os.Stdout, os.Stderr)
	case "run":
		rfs := flag.NewFlagSet("run", flag.ContinueOnError)
		rfs.SetOutput(os.Stderr)
		goal := rfs.String("goal", "", "Goal for the agent to accomplish")
		if err := rfs.Parse(rest[1:]); err != nil {
			if err == flag.ErrHelp {
				return 0
			}
			return 2
		}
		if *goal == "" {
			fmt.Fprintln(os.Stderr, "error: the following arguments are required: --goal")
			return 2
		}
		return cmdRun(ctx, cfg, *goal, os.Stdout, os.Stderr)
	case "core":
		if len(rest) < 2 {
			fmt.Fprint(os.Stdout, coreUsageText)
			return 1
		}
		switch rest[1] {
		case "start":
			return cmdCoreStart(cfg, os.Stdout, os.Stderr)
		case "stop":
			return cmdCoreStop(cfg, os.Stdout, os.Stderr)
		case "status":
			return cmdCoreStatus(cfg, os.Stdout)
		default:
			fmt.Fprintf(os.Stderr, "error: invalid core command: %s\n", rest[1])
			fmt.Fprint(os.Stdout, coreUsageText)
			return 2
		}
	case "trace":
		tfs := flag.NewFlagSet("trace", flag.ContinueOnError)
		tfs.SetOutput(os.Stderr)
		layer := tfs.String("layer", "", "Filter by layer (ipc, event, llm)")
		direction := tfs.String("direction", "", "Filter by direction (e.g. CORE→LLM)")
		raw := tfs.Bool("raw", false, "Output raw NDJSON")
		follow := tfs.Bool("follow", false, "Follow new records")
		followShort := tfs.Bool("f", false, "Follow new records")
		if err := tfs.Parse(rest[1:]); err != nil {
			if err == flag.ErrHelp {
				return 0
			}
			return 2
		}
		var runID *string
		if tfs.NArg() > 0 {
			v := tfs.Arg(0)
			runID = &v
		}
		if *layer != "" && *layer != "ipc" && *layer != "event" && *layer != "llm" {
			fmt.Fprintf(os.Stderr, "error: invalid layer: %s\n", *layer)
			return 2
		}
		return cmdTrace(ctx, cfg, traceOptions{
			RunID: runID, Layer: *layer, Direction: *direction,
			Raw: *raw, Follow: *follow || *followShort,
		}, os.Stdout, os.Stderr)
	default:
		fmt.Fprintf(os.Stderr, "error: invalid command: %s\n", rest[0])
		fmt.Fprint(os.Stdout, usageText)
		return 2
	}
}
