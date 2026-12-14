package transport

import (
	"net"
	"sync"

	"kama/internal/asyncqueue"
)

// Conn is the per-connection identity used by subscriptions and context.
// It owns an unbounded outbound queue and a single pump goroutine that writes
// complete JSON lines, so RPC responses and pushed events never interleave.
type Conn struct {
	ID     string
	Remote string
	nc     net.Conn
	out    *asyncqueue.Queue[[]byte]
	sink   func([]byte) bool // test-only sink; nil in production
	once   sync.Once
}

func newConn(nc net.Conn, id string) *Conn {
	remote := "<unknown>"
	if a := nc.RemoteAddr(); a != nil {
		remote = a.String()
	}
	return &Conn{ID: id, Remote: remote, nc: nc, out: asyncqueue.New[[]byte]()}
}

// Enqueue queues a complete line for ordered delivery to this client.
func (c *Conn) Enqueue(line []byte) bool {
	if c.sink != nil {
		return c.sink(line)
	}
	if c.out == nil {
		return false
	}
	return c.out.Push(line)
}

func (c *Conn) pump() {
	for {
		line, ok := c.out.Pop()
		if !ok {
			return
		}
		if _, err := c.nc.Write(line); err != nil {
			return
		}
	}
}

func (c *Conn) close() {
	c.once.Do(func() {
		c.out.Close()
		_ = c.nc.Close()
	})
}
