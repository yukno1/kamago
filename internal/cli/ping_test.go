package cli

import (
	"bufio"
	"bytes"
	"fmt"
	"net"
	"strings"
	"testing"

	"kama/internal/config"
)

func TestCmdPingSuccess(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	var port int
	fmt.Sscanf(portStr, "%d", &port)

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		line, _ := bufio.NewReader(conn).ReadString('\n')
		if !strings.Contains(line, `"method":"core.ping"`) || !strings.Contains(line, `"client":"cli/0.0.1"`) {
			return
		}
		fmt.Fprintln(conn, `{"jsonrpc":"2.0","id":"cli-1","result":{"server_version":"0.0.1","uptime_ms":42,"received_at":"t"}}`)
	}()

	cfg := &config.Config{Host: host, Port: port}
	var out, errOut bytes.Buffer
	if code := cmdPing(cfg, "0.0.1", &out, &errOut); code != 0 {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if got := out.String(); !strings.HasPrefix(got, "pong server=0.0.1 uptime=42ms latency=") {
		t.Fatalf("stdout = %q", got)
	}
}

func TestCmdPingRefused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	var port int
	fmt.Sscanf(portStr, "%d", &port)
	_ = ln.Close()

	cfg := &config.Config{Host: host, Port: port}
	var out, errOut bytes.Buffer
	if code := cmdPing(cfg, "0.0.1", &out, &errOut); code != 1 {
		t.Fatalf("exit = %d", code)
	}
	want := fmt.Sprintf("error: core not running (%s:%d)\n", host, port)
	if errOut.String() != want {
		t.Fatalf("stderr = %q, want %q", errOut.String(), want)
	}
}
