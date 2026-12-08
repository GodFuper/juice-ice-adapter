package e2e

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// RpcMessage represents an incoming JSON-RPC 2.0 request, notification, or response.
type RpcMessage struct {
	JSONRPC string            `json:"jsonrpc"`
	ID      *int64            `json:"id,omitempty"`
	Method  string            `json:"method,omitempty"`
	Params  []json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage   `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// RpcClient speaks newline-delimited JSON-RPC 2.0 and validates JJsonPeer framing rules
// (brace depth without string tracking, and ASCII-only bytes).
type RpcClient struct {
	conn       net.Conn
	mu         sync.Mutex
	nextID     int64
	pending    map[int64]chan RpcMessage
	onNotify   func(RpcMessage)
	framingErr error
	done       chan struct{}
}

func NewRpcClient(conn net.Conn, onNotify func(RpcMessage)) *RpcClient {
	c := &RpcClient{
		conn:     conn,
		nextID:   1,
		pending:  make(map[int64]chan RpcMessage),
		onNotify: onNotify,
		done:     make(chan struct{}),
	}
	go c.readLoop()
	return c
}

func (c *RpcClient) readLoop() {
	defer close(c.done)
	r := bufio.NewReader(c.conn)
	var buf []byte
	depth := 0
	for {
		b, err := r.ReadByte()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				c.mu.Lock()
				if c.framingErr == nil {
					c.framingErr = err
				}
				c.mu.Unlock()
			}
			return
		}
		if b >= 0x80 {
			c.mu.Lock()
			c.framingErr = fmt.Errorf("non-ASCII byte 0x%02x in JJsonPeer stream", b)
			c.mu.Unlock()
			return
		}
		buf = append(buf, b)
		if b == '{' {
			depth++
		} else if b == '}' {
			depth--
			if depth == 0 {
				var msg RpcMessage
				if err := json.Unmarshal(buf, &msg); err != nil {
					c.mu.Lock()
					c.framingErr = fmt.Errorf("JJsonPeer unmarshal error: %w (%s)", err, string(buf))
					c.mu.Unlock()
					return
				}
				buf = buf[:0]
				c.dispatch(msg)
			} else if depth < 0 {
				c.mu.Lock()
				c.framingErr = errors.New("negative JJsonPeer brace depth")
				c.mu.Unlock()
				return
			}
		}
	}
}

func (c *RpcClient) SetOnNotify(fn func(RpcMessage)) {
	c.mu.Lock()
	c.onNotify = fn
	c.mu.Unlock()
}

func (c *RpcClient) dispatch(msg RpcMessage) {
	if msg.Method != "" {
		c.mu.Lock()
		fn := c.onNotify
		c.mu.Unlock()
		if fn != nil {
			fn(msg)
		}
		return
	}
	if msg.ID != nil {
		c.mu.Lock()
		ch := c.pending[*msg.ID]
		delete(c.pending, *msg.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- msg
		}
	}
}

func (c *RpcClient) Call(method string, params ...any) (RpcMessage, error) {
	c.mu.Lock()
	id := c.nextID
	c.nextID++
	ch := make(chan RpcMessage, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	if params == nil {
		params = []any{}
	}
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return RpcMessage{}, err
	}
	payload = append(payload, '\n')
	if _, err := c.conn.Write(payload); err != nil {
		return RpcMessage{}, err
	}
	select {
	case resp := <-ch:
		if resp.Error != nil {
			return resp, fmt.Errorf("rpc %s error %d: %s", method, resp.Error.Code, resp.Error.Message)
		}
		return resp, nil
	case <-c.done:
		c.mu.Lock()
		fe := c.framingErr
		c.mu.Unlock()
		if fe != nil {
			return RpcMessage{}, fe
		}
		return RpcMessage{}, errors.New("rpc connection closed")
	case <-time.After(10 * time.Second):
		return RpcMessage{}, fmt.Errorf("rpc %s timed out", method)
	}
}

func (c *RpcClient) FramingError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.framingErr
}
