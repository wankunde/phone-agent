package provider

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"

	"github.com/creack/pty"

	"phone-agent/internal/domain"
)

type PTYAdapter struct{}

func (PTYAdapter) Kind() domain.ProviderKind { return domain.ProviderPTY }
func (PTYAdapter) Mode() domain.SessionMode  { return domain.ModePTY }
func (PTYAdapter) Probe(context.Context) domain.Capabilities {
	return domain.Capabilities{Terminal: true, Interrupt: true}
}
func (PTYAdapter) Start(_ context.Context, spec domain.SessionSpec) (Run, error) {
	argv := spec.Argv
	if len(argv) == 0 {
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "/bin/sh"
		}
		argv = []string{shell, "-l"}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = spec.Workspace.Path
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 100, Rows: 30})
	if err != nil {
		return nil, fmt.Errorf("start terminal: %w", err)
	}
	run := &ptyRun{cmd: cmd, file: ptmx, events: make(chan Event, 64), done: make(chan struct{})}
	go run.read()
	return run, nil
}

type ptyRun struct {
	cmd    *exec.Cmd
	file   *os.File
	events chan Event
	done   chan struct{}
	once   sync.Once
	mu     sync.Mutex
	closed bool
}

func (r *ptyRun) Events() <-chan Event  { return r.events }
func (r *ptyRun) Done() <-chan struct{} { return r.done }
func (r *ptyRun) read() {
	defer r.once.Do(func() { close(r.done) })
	defer close(r.events)
	buf := make([]byte, 32*1024)
	for {
		n, err := r.file.Read(buf)
		if n > 0 {
			r.events <- Event{Type: "pty.output", Payload: map[string]any{"data": append([]byte(nil), buf[:n]...)}}
		}
		if err != nil {
			if err != io.EOF {
				r.events <- Event{Type: "error", Payload: map[string]any{"message": err.Error()}}
			}
			return
		}
	}
}
func (r *ptyRun) SendTurn(context.Context, string) error { return ErrUnsupported }
func (r *ptyRun) Input(_ context.Context, data []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return io.ErrClosedPipe
	}
	_, err := r.file.Write(data)
	return err
}
func (r *ptyRun) Resize(_ context.Context, cols, rows int) error {
	if cols < 1 || rows < 1 || cols > 1000 || rows > 500 {
		return fmt.Errorf("invalid terminal size")
	}
	return pty.Setsize(r.file, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
}
func (r *ptyRun) ResolveApproval(string, bool) error { return ErrUnsupported }
func (r *ptyRun) Interrupt(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	_, err := r.file.Write([]byte{3})
	return err
}
func (r *ptyRun) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	_ = r.file.Close()
	if r.cmd.Process != nil {
		_ = r.cmd.Process.Kill()
	}
	return nil
}
