package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"

	"kama/internal/config"
	"kama/internal/protocol"
)

// cmdPing mirrors commands/ping.py:15-51: a raw TCP request (not SocketClient),
// 10s reply timeout, and exact stdout/stderr wording.
func cmdPing(cfg *config.Config, version string, out, errOut io.Writer) int {
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	start := time.Now()
	conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		fmt.Fprintf(errOut, "error: core not running (%s:%d)\n", cfg.Host, cfg.Port)
		return 1
	}
	defer conn.Close()

	params, _ := json.Marshal(protocol.PingParams{Client: "cli/" + version})
	req := protocol.Request{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`"cli-1"`),
		Method:  protocol.MethodPing,
		Params:  params,
	}
	line, err := json.Marshal(req)
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		fmt.Fprintf(errOut, "error: core not running (%s:%d)\n", cfg.Host, cfg.Port)
		return 1
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	raw, err := bufio.NewReader(conn).ReadBytes('\n')
	latencyMS := int(time.Since(start).Milliseconds())
	if err != nil {
		fmt.Fprintf(errOut, "error: core not running (%s:%d)\n", cfg.Host, cfg.Port)
		return 1
	}

	var probe struct {
		Error *protocol.ErrorObject `json:"error"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		fmt.Fprintf(errOut, "error: invalid response from core: %v\n", err)
		return 1
	}
	if probe.Error != nil {
		fmt.Fprintf(errOut, "error: %d %s\n", probe.Error.Code, probe.Error.Message)
		return 1
	}

	var resp struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		fmt.Fprintf(errOut, "error: invalid response from core: %v\n", err)
		return 1
	}
	v, err := protocol.DecodeResult(protocol.MethodPing, resp.Result)
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	pong, ok := v.(*protocol.PongResult)
	if !ok {
		fmt.Fprintln(errOut, "error: invalid pong result")
		return 1
	}
	fmt.Fprintf(out, "pong server=%s uptime=%dms latency=%dms\n",
		pong.ServerVersion, pong.UptimeMS, latencyMS)
	return 0
}
