package debugger

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// dapMsg 是 Debug Adapter Protocol 的一帧（请求/响应/事件共用）。
type dapMsg struct {
	Seq       int            `json:"seq"`
	Type      string         `json:"type"`
	Request   string         `json:"request,omitempty"`
	Command   string         `json:"command,omitempty"`
	Arguments map[string]any `json:"arguments,omitempty"`
	Event     string         `json:"event,omitempty"`
	Body      map[string]any `json:"body,omitempty"`
	Success   bool           `json:"success"`
	Message   string         `json:"message,omitempty"`
	ID        int            `json:"request_seq,omitempty"`
}

// dapClient 是最小实现：一进一出两条线，响应按 request_seq 配对，事件交给回调。
type dapClient struct {
	conn net.Conn
	r    *bufio.Reader

	mu     sync.Mutex
	seq    int
	waits  map[int]chan dapMsg
	closed bool

	onEvent func(dapMsg)
}

func newDAPClient(conn net.Conn) *dapClient {
	c := &dapClient{conn: conn, r: bufio.NewReaderSize(conn, 64<<10), waits: map[int]chan dapMsg{}}
	go c.readLoop()
	return c
}

func (c *dapClient) readLoop() {
	for {
		m, err := readDAPMessage(c.r)
		if err != nil {
			c.mu.Lock()
			c.closed = true
			for id, ch := range c.waits {
				close(ch)
				delete(c.waits, id)
			}
			c.mu.Unlock()
			return
		}
		if m.Type == "response" {
			c.mu.Lock()
			ch := c.waits[m.ID]
			delete(c.waits, m.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- m
			}
			continue
		}
		if m.Type == "event" && c.onEvent != nil {
			c.onEvent(m)
		}
	}
}

func readDAPMessage(r *bufio.Reader) (dapMsg, error) {
	var zero dapMsg
	length := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return zero, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "content-length:") {
			v := strings.TrimSpace(line[len("content-length:"):])
			n, err := strconv.Atoi(v)
			if err != nil {
				return zero, fmt.Errorf("DAP 头里的长度不对: %w", err)
			}
			length = n
		}
	}
	if length < 0 {
		return zero, fmt.Errorf("DAP 帧缺少 Content-Length")
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(r, buf); err != nil {
		return zero, err
	}
	var m dapMsg
	if err := json.Unmarshal(buf, &m); err != nil {
		return zero, fmt.Errorf("DAP 帧不是合法 JSON: %w", err)
	}
	return m, nil
}

// request 发一条请求并等它的响应；超时视为调试器失联。
func (c *dapClient) request(command string, args map[string]any, timeout time.Duration) (dapMsg, error) {
	var zero dapMsg
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return zero, fmt.Errorf("调试器已断开")
	}
	c.seq++
	id := c.seq
	ch := make(chan dapMsg, 1)
	c.waits[id] = ch
	c.mu.Unlock()

	msg := dapMsg{Seq: id, Type: "request", Command: command, Arguments: args}
	if err := c.write(msg); err != nil {
		return zero, err
	}
	select {
	case resp, ok := <-ch:
		if !ok {
			return zero, fmt.Errorf("调试器已断开")
		}
		if !resp.Success {
			reason := resp.Message
			if reason == "" {
				reason = "调试器拒绝了 " + command
			}
			return resp, fmt.Errorf("%s", reason)
		}
		return resp, nil
	case <-time.After(timeout):
		c.mu.Lock()
		delete(c.waits, id)
		c.mu.Unlock()
		return zero, fmt.Errorf("等调试器回应 %s 超时", command)
	}
}

// send 只发不等：launch 这类响应要等 configurationDone 之后才回来的请求用它。
func (c *dapClient) send(command string, args map[string]any) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return fmt.Errorf("调试器已断开")
	}
	c.seq++
	id := c.seq
	c.mu.Unlock()
	return c.write(dapMsg{Seq: id, Type: "request", Command: command, Arguments: args})
}

func (c *dapClient) write(m dapMsg) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fmt.Errorf("调试器已断开")
	}
	_, err = c.conn.Write([]byte(fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(raw), raw)))
	return err
}

func (c *dapClient) close() {
	c.mu.Lock()
	c.closed = true
	conn := c.conn
	c.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}