package domain

import (
	"encoding/json"
	"time"
)

type ProviderKind string

const (
	ProviderCodex  ProviderKind = "codex"
	ProviderClaude ProviderKind = "claude"
	ProviderPTY    ProviderKind = "pty"
	ProviderMock   ProviderKind = "mock"
)

type SessionMode string

const (
	ModeStructured SessionMode = "structured"
	ModePTY        SessionMode = "pty"
)

type SessionStatus string

const (
	StatusStarting    SessionStatus = "starting"
	StatusReady       SessionStatus = "ready"
	StatusRunning     SessionStatus = "running"
	StatusWaiting     SessionStatus = "waiting_approval"
	StatusIdle        SessionStatus = "idle"
	StatusInterrupted SessionStatus = "interrupted"
	StatusFailed      SessionStatus = "failed"
	StatusClosed      SessionStatus = "closed"
)

type Workspace struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Path      string    `json:"path"`
	IsGit     bool      `json:"isGit"`
	CreatedAt time.Time `json:"createdAt"`
}

type ControlLease struct {
	DeviceID  string    `json:"deviceId,omitempty"`
	Local     bool      `json:"local"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type Session struct {
	ID                string        `json:"id"`
	Provider          ProviderKind  `json:"provider"`
	Mode              SessionMode   `json:"mode"`
	WorkspaceID       string        `json:"workspaceId"`
	Title             string        `json:"title"`
	Status            SessionStatus `json:"status"`
	Sequence          int64         `json:"sequence"`
	Revision          int64         `json:"revision"`
	ProviderSessionID string        `json:"providerSessionId,omitempty"`
	Control           *ControlLease `json:"control,omitempty"`
	CreatedAt         time.Time     `json:"createdAt"`
	UpdatedAt         time.Time     `json:"updatedAt"`
}

type SessionEvent struct {
	Sequence  int64           `json:"sequence"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"createdAt"`
}

type ApprovalStatus string

const (
	ApprovalPending  ApprovalStatus = "pending"
	ApprovalApproved ApprovalStatus = "approved"
	ApprovalDenied   ApprovalStatus = "denied"
	ApprovalCanceled ApprovalStatus = "canceled"
)

type Approval struct {
	ID                string          `json:"id"`
	SessionID         string          `json:"sessionId"`
	ProviderRequestID string          `json:"-"`
	Title             string          `json:"title"`
	Detail            json.RawMessage `json:"detail"`
	Status            ApprovalStatus  `json:"status"`
	DecidedBy         string          `json:"decidedBy,omitempty"`
	CreatedAt         time.Time       `json:"createdAt"`
	DecidedAt         *time.Time      `json:"decidedAt,omitempty"`
}

type Command struct {
	ID        string          `json:"id"`
	SessionID string          `json:"sessionId"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
	Status    string          `json:"status"`
	Error     string          `json:"error,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

type Capabilities struct {
	Structured       bool     `json:"structured"`
	Streaming        bool     `json:"streaming"`
	Interrupt        bool     `json:"interrupt"`
	Approvals        bool     `json:"approvals"`
	Resume           bool     `json:"resume"`
	Terminal         bool     `json:"terminal"`
	UnsupportedNotes []string `json:"unsupportedNotes,omitempty"`
}

type CreateSessionRequest struct {
	Provider    ProviderKind `json:"provider"`
	WorkspaceID string       `json:"workspaceId"`
	Title       string       `json:"title"`
	Argv        []string     `json:"argv,omitempty"`
}

type SessionSpec struct {
	SessionID         string
	Provider          ProviderKind
	Mode              SessionMode
	Workspace         Workspace
	Title             string
	Argv              []string
	ProviderSessionID string
}

type Snapshot struct {
	Session      Session        `json:"session"`
	Approvals    []Approval     `json:"approvals"`
	Events       []SessionEvent `json:"events"`
	Capabilities Capabilities   `json:"capabilities"`
}

type PairingResult struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
}
