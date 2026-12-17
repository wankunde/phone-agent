export type Provider = "codex" | "claude" | "pty" | "mock";
export type SessionMode = "structured" | "pty";

export interface Capabilities {
  structured: boolean;
  streaming: boolean;
  interrupt: boolean;
  approvals: boolean;
  resume: boolean;
  terminal: boolean;
  unsupportedNotes?: string[];
}

export interface ProviderInfo {
  kind: Provider;
  mode: SessionMode;
  capabilities: Capabilities;
}

export interface Workspace {
  id: string;
  name: string;
  path: string;
  isGit: boolean;
  createdAt: string;
}

export interface ControlLease {
  deviceId?: string;
  local: boolean;
  expiresAt: string;
}

export interface Session {
  id: string;
  provider: Provider;
  mode: SessionMode;
  workspaceId: string;
  title: string;
  status: string;
  sequence: number;
  revision: number;
  providerSessionId?: string;
  control?: ControlLease;
  createdAt: string;
  updatedAt: string;
}

export interface SessionEvent {
  sequence: number;
  type: string;
  payload: unknown;
  createdAt: string;
}

export interface Approval {
  id: string;
  sessionId: string;
  title: string;
  detail: unknown;
  status: "pending" | "approved" | "denied" | "canceled";
  decidedBy?: string;
  createdAt: string;
  decidedAt?: string;
}

export interface Snapshot {
  session: Session;
  approvals: Approval[];
  events: SessionEvent[];
  capabilities: Capabilities;
}

export interface Device {
  id: string;
  name: string;
  createdAt: string;
  lastSeenAt?: string;
  revoked: boolean;
}

export interface FileChange {
  path: string;
  status: string;
  untracked?: boolean;
}

export interface WorkspaceChanges {
  available: boolean;
  reason?: string;
  files: FileChange[];
  diff: string;
  truncated: boolean;
}
