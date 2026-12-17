package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"sync"
)

type rpcMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type jsonProcess struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  int64
	pending map[string]chan rpcMessage
	closed  chan struct{}
	onMsg   func(rpcMessage)
	onRaw   func([]byte)
}

func startJSONProcess(ctx context.Context, name string, args []string, cwd string, env []string, onMessage func(rpcMessage)) (*jsonProcess, error) {
	return startLineProcess(ctx, name, args, cwd, env, onMessage, nil)
}

func startRawJSONProcess(ctx context.Context, name string, args []string, cwd string, onLine func([]byte)) (*jsonProcess, error) {
	return startLineProcess(ctx, name, args, cwd, nil, nil, onLine)
}

func startLineProcess(ctx context.Context, name string, args []string, cwd string, env []string, onMessage func(rpcMessage), onRaw func([]byte)) (*jsonProcess, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = cwd
	if len(env) > 0 {
		cmd.Env = append(cmd.Environ(), env...)
	}
	configureProcessGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	p := &jsonProcess{
		cmd: cmd, stdin: stdin, pending: make(map[string]chan rpcMessage), closed: make(chan struct{}),
		onMsg: onMessage, onRaw: onRaw,
	}
	go p.read(stdout)
	go func() {
		select {
		case <-ctx.Done():
			_ = p.Close()
		case <-p.closed:
		}
	}()
	return p, nil
}

func rpcKey(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(raw)
}

func (p *jsonProcess) read(reader io.Reader) {
	defer p.failPending()
	buf := bufio.NewReaderSize(reader, 64*1024)
	for {
		line, err := buf.ReadBytes('\n')
		if len(line) > 0 {
			if len(line) > 16*1024*1024 {
				break
			}
			if p.onRaw != nil {
				p.onRaw(line)
			} else {
				var message rpcMessage
				if json.Unmarshal(line, &message) == nil {
					if len(message.ID) > 0 && message.Method == "" {
						p.mu.Lock()
						wait := p.pending[rpcKey(message.ID)]
						delete(p.pending, rpcKey(message.ID))
						p.mu.Unlock()
						if wait != nil {
							wait <- message
						}
					} else if p.onMsg != nil {
						p.onMsg(message)
					}
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *jsonProcess) failPending() {
	p.mu.Lock()
	for key, wait := range p.pending {
		wait <- rpcMessage{Error: &rpcError{Code: -1, Message: "provider process exited"}}
		delete(p.pending, key)
	}
	p.mu.Unlock()
	select {
	case <-p.closed:
	default:
		close(p.closed)
	}
}

func (p *jsonProcess) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	p.mu.Lock()
	p.nextID++
	id := p.nextID
	key := strconv.FormatInt(id, 10)
	wait := make(chan rpcMessage, 1)
	p.pending[key] = wait
	p.mu.Unlock()
	if err := p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		p.mu.Lock()
		delete(p.pending, key)
		p.mu.Unlock()
		return nil, err
	}
	select {
	case response := <-wait:
		if response.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, response.Error.Message)
		}
		return response.Result, nil
	case <-p.closed:
		return nil, errors.New("provider process exited")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *jsonProcess) reply(id json.RawMessage, result any) error {
	return p.write(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (p *jsonProcess) replyError(id json.RawMessage, code int, message string) error {
	return p.write(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
}

func (p *jsonProcess) write(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err = p.stdin.Write(append(data, '\n'))
	return err
}

func (p *jsonProcess) Close() error {
	if p.cmd.Process == nil {
		return nil
	}
	terminateProcess(p.cmd)
	_ = p.stdin.Close()
	return nil
}
