package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"time"

	"phone-agent/internal/domain"
	"phone-agent/internal/provider"
	"phone-agent/internal/store"
)

var (
	ErrNoControl  = errors.New("this device does not hold control of the session")
	ErrBusy       = errors.New("the session is already running a turn")
	ErrBadRequest = errors.New("bad request")
)

type Manager struct {
	store    *store.Store
	registry *provider.Registry
	hub      *Hub
	now      func() time.Time

	mu   sync.Mutex
	runs map[string]provider.Run
	wg   sync.WaitGroup
}

func NewManager(st *store.Store, registry *provider.Registry) *Manager {
	manager := &Manager{
		store: st, registry: registry, hub: NewHub(), now: time.Now,
		runs: make(map[string]provider.Run),
	}
	ctx := context.Background()
	_ = st.CancelPendingApprovals(ctx, time.Now())
	if sessions, err := st.Sessions(ctx); err == nil {
		for _, session := range sessions {
			switch session.Status {
			case domain.StatusStarting, domain.StatusReady, domain.StatusRunning, domain.StatusWaiting, domain.StatusIdle:
				_ = st.TransitionSession(ctx, session.ID, domain.StatusInterrupted, time.Now())
				manager.append(ctx, session.ID, "session.interrupted", map[string]any{
					"message": "The runtime restarted. The previous process cannot be reattached; resume must be explicit.",
				})
			}
		}
	}
	return manager
}

func (m *Manager) Hub() *Hub { return m.hub }

type ProviderInfo struct {
	Kind         domain.ProviderKind `json:"kind"`
	Mode         domain.SessionMode  `json:"mode"`
	Capabilities domain.Capabilities `json:"capabilities"`
}

func (m *Manager) Providers(ctx context.Context) []ProviderInfo {
	var out []ProviderInfo
	for _, item := range []struct {
		kind domain.ProviderKind
		mode domain.SessionMode
	}{
		{domain.ProviderCodex, domain.ModeStructured},
		{domain.ProviderClaude, domain.ModeStructured},
		{domain.ProviderPTY, domain.ModePTY},
		{domain.ProviderMock, domain.ModeStructured},
	} {
		_, capabilities, err := m.registry.Adapter(item.kind, item.mode)
		if err == nil {
			out = append(out, ProviderInfo{Kind: item.kind, Mode: item.mode, Capabilities: capabilities})
		}
	}
	return out
}

func newID() string {
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(data[:])
}

func (m *Manager) AddWorkspace(ctx context.Context, name, path string) (domain.Workspace, error) {
	if filepathIsAbs(path) == false {
		return domain.Workspace{}, fmt.Errorf("%w: workspace path must be absolute", ErrBadRequest)
	}
	resolved, err := realPath(path)
	if err != nil {
		return domain.Workspace{}, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	info, err := osStat(resolved)
	if err != nil || !info.IsDir() {
		return domain.Workspace{}, fmt.Errorf("%w: workspace is not a directory", ErrBadRequest)
	}
	if name == "" {
		name = baseName(resolved)
	}
	isGit := false
	if stat, err := osStat(joinPath(resolved, ".git")); err == nil && stat != nil {
		isGit = true
	}
	workspace := domain.Workspace{ID: newID(), Name: name, Path: resolved, IsGit: isGit, CreatedAt: m.now()}
	if err := m.store.AddWorkspace(ctx, workspace); err != nil {
		return domain.Workspace{}, err
	}
	return workspace, nil
}

func (m *Manager) CreateSession(ctx context.Context, request domain.CreateSessionRequest) (domain.Session, error) {
	if request.Provider == "" || request.WorkspaceID == "" {
		return domain.Session{}, ErrBadRequest
	}
	workspace, err := m.store.Workspace(ctx, request.WorkspaceID)
	if err != nil {
		return domain.Session{}, err
	}
	mode := domain.ModeStructured
	if request.Provider == domain.ProviderPTY {
		mode = domain.ModePTY
	}
	adapter, capabilities, err := m.registry.Adapter(request.Provider, mode)
	if err != nil {
		return domain.Session{}, err
	}
	if mode == domain.ModeStructured && !capabilities.Structured {
		note := "provider is unavailable"
		if len(capabilities.UnsupportedNotes) > 0 {
			note = capabilities.UnsupportedNotes[0]
		}
		return domain.Session{}, fmt.Errorf("%w: %s", provider.ErrUnsupported, note)
	}
	title := request.Title
	if title == "" {
		title = string(request.Provider) + " session"
	}
	now := m.now()
	session := domain.Session{
		ID: newID(), Provider: request.Provider, Mode: mode, WorkspaceID: workspace.ID,
		Title: title, Status: domain.StatusStarting, CreatedAt: now, UpdatedAt: now,
	}
	if err := m.store.CreateSession(ctx, session); err != nil {
		return domain.Session{}, err
	}
	m.append(ctx, session.ID, "session.created", map[string]any{
		"provider": session.Provider, "mode": session.Mode, "title": session.Title,
	})
	run, err := adapter.Start(context.Background(), domain.SessionSpec{
		SessionID: session.ID, Provider: session.Provider, Mode: session.Mode,
		Workspace: workspace, Title: title, Argv: request.Argv,
	})
	if err != nil {
		_ = m.store.TransitionSession(ctx, session.ID, domain.StatusFailed, m.now())
		m.append(ctx, session.ID, "session.failed", map[string]any{"message": err.Error()})
		return m.store.Session(ctx, session.ID)
	}
	m.mu.Lock()
	m.runs[session.ID] = run
	m.mu.Unlock()
	if err := m.store.TransitionSession(ctx, session.ID, domain.StatusReady, m.now()); err != nil {
		_ = run.Close()
		return domain.Session{}, err
	}
	m.append(ctx, session.ID, "session.ready", map[string]any{})
	m.wg.Add(1)
	go m.consume(session.ID, run)
	return m.store.Session(ctx, session.ID)
}

func (m *Manager) ResumeSession(ctx context.Context, sessionID string) (domain.Session, error) {
	session, err := m.store.Session(ctx, sessionID)
	if err != nil {
		return domain.Session{}, err
	}
	switch session.Status {
	case domain.StatusInterrupted, domain.StatusFailed, domain.StatusClosed:
	default:
		return domain.Session{}, fmt.Errorf("%w: session is already active", ErrBadRequest)
	}
	if session.ProviderSessionID == "" {
		return domain.Session{}, fmt.Errorf("%w: this session has no saved provider conversation", ErrBadRequest)
	}
	workspace, err := m.store.Workspace(ctx, session.WorkspaceID)
	if err != nil {
		return domain.Session{}, err
	}
	adapter, capabilities, err := m.registry.Adapter(session.Provider, session.Mode)
	if err != nil {
		return domain.Session{}, err
	}
	if !capabilities.Resume {
		return domain.Session{}, fmt.Errorf("%w: this provider cannot resume saved conversations", provider.ErrUnsupported)
	}
	if session.Control != nil {
		if _, err := m.store.SetControl(ctx, session.ID, nil, session.Revision, m.now()); err != nil {
			return domain.Session{}, err
		}
	}
	_ = m.store.TransitionSession(ctx, session.ID, domain.StatusStarting, m.now())
	m.append(ctx, session.ID, "session.resuming", map[string]any{"providerSessionId": session.ProviderSessionID})
	run, err := adapter.Start(context.Background(), domain.SessionSpec{
		SessionID: session.ID, Provider: session.Provider, Mode: session.Mode,
		Workspace: workspace, Title: session.Title, ProviderSessionID: session.ProviderSessionID,
	})
	if err != nil {
		_ = m.store.TransitionSession(ctx, session.ID, domain.StatusFailed, m.now())
		m.append(ctx, session.ID, "session.failed", map[string]any{"message": err.Error()})
		return m.store.Session(ctx, session.ID)
	}
	m.mu.Lock()
	m.runs[session.ID] = run
	m.mu.Unlock()
	if err := m.store.TransitionSession(ctx, session.ID, domain.StatusReady, m.now()); err != nil {
		_ = run.Close()
		return domain.Session{}, err
	}
	m.append(ctx, session.ID, "session.resumed", map[string]any{})
	m.wg.Add(1)
	go m.consume(session.ID, run)
	return m.store.Session(ctx, session.ID)
}

func (m *Manager) consume(sessionID string, run provider.Run) {
	defer m.wg.Done()
	events := run.Events()
	for {
		var event provider.Event
		var ok bool
		select {
		case event, ok = <-events:
			if !ok {
				break
			}
		case <-run.Done():
			for {
				select {
				case buffered, open := <-events:
					if !open {
						ok = false
						break
					}
					m.handleProviderEvent(sessionID, buffered)
				default:
					ok = false
				}
				if !ok {
					break
				}
			}
		}
		if !ok {
			break
		}
		m.handleProviderEvent(sessionID, event)
	}
	m.mu.Lock()
	delete(m.runs, sessionID)
	m.mu.Unlock()
	_ = m.store.TransitionSession(context.Background(), sessionID, domain.StatusClosed, m.now())
	m.append(context.Background(), sessionID, "session.closed", map[string]any{})
}

func (m *Manager) handleProviderEvent(sessionID string, event provider.Event) {
	ctx := context.Background()
	switch event.Type {
	case "approval.requested":
		detail, _ := json.Marshal(event.Payload)
		title := "Approve agent action"
		if values, ok := event.Payload.(map[string]any); ok {
			if value, ok := values["title"].(string); ok {
				title = value
			}
			if value, ok := values["detail"]; ok {
				detail, _ = json.Marshal(value)
			}
		}
		approval := domain.Approval{
			ID: newID(), SessionID: sessionID, ProviderRequestID: event.ProviderRequestID,
			Title: title, Detail: detail, Status: domain.ApprovalPending, CreatedAt: m.now(),
		}
		if err := m.store.CreateApproval(ctx, approval); err == nil {
			_ = m.store.TransitionSession(ctx, sessionID, domain.StatusWaiting, m.now())
			m.append(ctx, sessionID, "approval.requested", approval)
		}
	case "message.delta":
		_ = m.store.TransitionSession(ctx, sessionID, domain.StatusRunning, m.now())
		m.append(ctx, sessionID, event.Type, event.Payload)
	case "turn.started":
		_ = m.store.TransitionSession(ctx, sessionID, domain.StatusRunning, m.now())
		m.append(ctx, sessionID, event.Type, event.Payload)
	case "turn.completed":
		_ = m.store.TransitionSession(ctx, sessionID, domain.StatusIdle, m.now())
		m.append(ctx, sessionID, event.Type, event.Payload)
	case "provider.session":
		if values, ok := event.Payload.(map[string]any); ok {
			if id, ok := values["id"].(string); ok {
				_ = m.store.SetProviderSessionID(ctx, sessionID, id, m.now())
			}
		}
	case "tool.started", "tool.completed", "pty.output", "error":
		m.append(ctx, sessionID, event.Type, event.Payload)
	}
}

func (m *Manager) append(ctx context.Context, sessionID, eventType string, payload any) {
	event, err := m.store.AppendEvent(ctx, sessionID, eventType, payload, m.now())
	if err == nil {
		m.hub.Publish(sessionID, event)
	}
}

func (m *Manager) Snapshot(ctx context.Context, sessionID string) (domain.Snapshot, error) {
	session, err := m.store.Session(ctx, sessionID)
	if err != nil {
		return domain.Snapshot{}, err
	}
	approvals, err := m.store.Approvals(ctx, sessionID)
	if err != nil {
		return domain.Snapshot{}, err
	}
	events, err := m.store.EventsAfter(ctx, sessionID, max(0, session.Sequence-200), 200)
	if err != nil {
		return domain.Snapshot{}, err
	}
	adapter, capabilities, _ := m.registry.Adapter(session.Provider, session.Mode)
	if adapter == nil {
		capabilities = domain.Capabilities{}
	}
	return domain.Snapshot{Session: session, Approvals: approvals, Events: events, Capabilities: capabilities}, nil
}

func (m *Manager) AcquireControl(ctx context.Context, sessionID, deviceID string, local bool) (domain.Session, error) {
	session, err := m.store.Session(ctx, sessionID)
	if err != nil {
		return domain.Session{}, err
	}
	now := m.now()
	if session.Control != nil && session.Control.ExpiresAt.After(now) {
		if !local && !session.Control.Local && session.Control.DeviceID != deviceID {
			return domain.Session{}, store.ErrConflict
		}
	}
	lease := &domain.ControlLease{DeviceID: deviceID, Local: local, ExpiresAt: now.Add(60 * time.Second)}
	if local {
		lease.ExpiresAt = now.Add(24 * time.Hour)
	}
	updated, err := m.store.SetControl(ctx, sessionID, lease, session.Revision, now)
	if err != nil {
		return domain.Session{}, err
	}
	m.append(ctx, sessionID, "control.changed", map[string]any{"local": local, "expiresAt": lease.ExpiresAt})
	return updated, nil
}

func (m *Manager) RenewControl(ctx context.Context, sessionID, deviceID string) (domain.Session, error) {
	return m.AcquireControl(ctx, sessionID, deviceID, false)
}

func (m *Manager) ReleaseControl(ctx context.Context, sessionID, deviceID string, local bool) error {
	session, err := m.store.Session(ctx, sessionID)
	if err != nil {
		return err
	}
	if session.Control == nil {
		return nil
	}
	if !local && (session.Control.Local || session.Control.DeviceID != deviceID) {
		return ErrNoControl
	}
	if _, err := m.store.SetControl(ctx, sessionID, nil, session.Revision, m.now()); err != nil {
		return err
	}
	m.append(ctx, sessionID, "control.changed", map[string]any{"released": true})
	return nil
}

func (m *Manager) RevokeDevice(ctx context.Context, deviceID string) error {
	if err := m.store.RevokeDevice(ctx, deviceID, m.now()); err != nil {
		return err
	}
	sessions, err := m.store.Sessions(ctx)
	if err != nil {
		return err
	}
	for _, session := range sessions {
		if session.Control == nil || session.Control.Local || session.Control.DeviceID != deviceID {
			continue
		}
		if _, err := m.store.SetControl(ctx, session.ID, nil, session.Revision, m.now()); err == nil {
			m.append(ctx, session.ID, "control.changed", map[string]any{"revokedDeviceId": deviceID})
		}
	}
	return nil
}

func (m *Manager) hasControl(session domain.Session, deviceID string, local bool) bool {
	if local {
		return true
	}
	now := m.now()
	return session.Control != nil && !session.Control.Local && session.Control.DeviceID == deviceID && session.Control.ExpiresAt.After(now)
}

type SendRequest struct {
	SessionID string
	DeviceID  string
	Local     bool
	CommandID string
	Kind      string
	Payload   json.RawMessage
}

func (m *Manager) Send(ctx context.Context, request SendRequest) (domain.Command, error) {
	if request.CommandID == "" || (len(request.CommandID) > 128) {
		return domain.Command{}, ErrBadRequest
	}
	session, err := m.store.Session(ctx, request.SessionID)
	if err != nil {
		return domain.Command{}, err
	}
	if !m.hasControl(session, request.DeviceID, request.Local) {
		return domain.Command{}, ErrNoControl
	}
	now := m.now()
	command := domain.Command{
		ID: request.CommandID, SessionID: request.SessionID, Kind: request.Kind,
		Payload: request.Payload, Status: "received", CreatedAt: now, UpdatedAt: now,
	}
	reserved, fresh, err := m.store.ReserveCommand(ctx, command)
	if err != nil {
		return domain.Command{}, err
	}
	if !fresh {
		return reserved, nil
	}
	m.mu.Lock()
	run := m.runs[request.SessionID]
	m.mu.Unlock()
	if run == nil {
		_ = m.store.FinishCommand(ctx, command.ID, "failed", "session is not running", now)
		return domain.Command{}, fmt.Errorf("%w: session is not running", ErrBadRequest)
	}
	switch request.Kind {
	case "turn":
		if (session.Status == domain.StatusRunning || session.Status == domain.StatusWaiting) && session.Mode == domain.ModeStructured {
			_ = m.store.FinishCommand(ctx, command.ID, "rejected", "a turn is already running", now)
			return domain.Command{}, ErrBusy
		}
		var payload struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(request.Payload, &payload) != nil || payload.Text == "" {
			_ = m.store.FinishCommand(ctx, command.ID, "rejected", "text is required", now)
			return domain.Command{}, ErrBadRequest
		}
		_ = m.store.TransitionSession(ctx, request.SessionID, domain.StatusRunning, now)
		m.append(ctx, request.SessionID, "message.user", map[string]any{"text": payload.Text, "commandId": command.ID})
		err = run.SendTurn(ctx, payload.Text)
	case "interrupt":
		err = run.Interrupt(ctx)
		if err == nil {
			m.cancelPendingApprovals(ctx, request.SessionID)
		}
	case "pty.input":
		var payload struct {
			Data string `json:"data"`
		}
		if json.Unmarshal(request.Payload, &payload) != nil {
			err = ErrBadRequest
		} else {
			var data []byte
			data, err = base64.StdEncoding.DecodeString(payload.Data)
			if err == nil && len(data) > 64*1024 {
				err = fmt.Errorf("%w: terminal input is too large", ErrBadRequest)
			}
			if err == nil {
				err = run.Input(ctx, data)
			}
		}
	case "pty.resize":
		var payload struct {
			Cols int `json:"cols"`
			Rows int `json:"rows"`
		}
		if json.Unmarshal(request.Payload, &payload) != nil {
			err = ErrBadRequest
		} else {
			err = run.Resize(ctx, payload.Cols, payload.Rows)
		}
	default:
		err = ErrBadRequest
	}
	status, message := "dispatched", ""
	if err != nil {
		status, message = "failed", err.Error()
	}
	_ = m.store.FinishCommand(ctx, command.ID, status, message, m.now())
	command.Status, command.Error = status, message
	if err != nil {
		return command, err
	}
	return command, nil
}

func (m *Manager) cancelPendingApprovals(ctx context.Context, sessionID string) {
	approvals, err := m.store.Approvals(ctx, sessionID)
	if err != nil {
		return
	}
	m.mu.Lock()
	run := m.runs[sessionID]
	m.mu.Unlock()
	for _, approval := range approvals {
		if approval.Status != domain.ApprovalPending {
			continue
		}
		decided, err := m.store.DecideApproval(ctx, approval.ID, string(domain.ApprovalCanceled), "runtime", m.now())
		if err != nil {
			continue
		}
		if run != nil {
			_ = run.ResolveApproval(decided.ProviderRequestID, false)
		}
		m.append(ctx, sessionID, "approval.decided", decided)
	}
}

func (m *Manager) DecideApproval(ctx context.Context, approvalID, deviceID string, local, approve bool) error {
	approval, err := m.store.Approval(ctx, approvalID)
	if err != nil {
		return err
	}
	session, err := m.store.Session(ctx, approval.SessionID)
	if err != nil {
		return err
	}
	if !m.hasControl(session, deviceID, local) {
		return ErrNoControl
	}
	status := string(domain.ApprovalDenied)
	if approve {
		status = string(domain.ApprovalApproved)
	}
	decidedBy := deviceID
	if local {
		decidedBy = "local"
	}
	approval, err = m.store.DecideApproval(ctx, approvalID, status, decidedBy, m.now())
	if err != nil {
		return err
	}
	m.mu.Lock()
	run := m.runs[approval.SessionID]
	m.mu.Unlock()
	if run != nil {
		if err := run.ResolveApproval(approval.ProviderRequestID, approve); err != nil {
			m.append(ctx, approval.SessionID, "approval.delivery_failed", map[string]any{
				"approvalId": approval.ID, "message": err.Error(),
			})
			return err
		}
	}
	_ = m.store.TransitionSession(ctx, approval.SessionID, domain.StatusRunning, m.now())
	m.append(ctx, approval.SessionID, "approval.decided", approval)
	return nil
}

func (m *Manager) Close(ctx context.Context) error {
	m.mu.Lock()
	runs := make([]provider.Run, 0, len(m.runs))
	sessionIDs := make([]string, 0, len(m.runs))
	for id, run := range m.runs {
		runs = append(runs, run)
		sessionIDs = append(sessionIDs, id)
	}
	m.runs = make(map[string]provider.Run)
	m.mu.Unlock()
	for _, run := range runs {
		_ = run.Close()
	}
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	for _, sessionID := range sessionIDs {
		_ = m.store.TransitionSession(ctx, sessionID, domain.StatusInterrupted, m.now())
		if ctx.Err() == nil {
			m.append(ctx, sessionID, "session.interrupted", map[string]any{"message": "The runtime stopped the live session."})
		}
	}
	return nil
}

func IsUnavailable(command string) bool {
	_, err := exec.LookPath(command)
	return err != nil
}
