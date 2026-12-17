import { FormEvent, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, APIError, commandId } from "./api";
import { TerminalView } from "./TerminalView";
import type {
  Approval,
  Device,
  Provider,
  ProviderInfo,
  Session,
  SessionEvent,
  Snapshot,
  Workspace,
  WorkspaceChanges,
} from "./types";

interface PairResult {
  deviceId: string;
  name: string;
}

interface Me {
  deviceId: string;
}

interface Block {
  kind: "user" | "assistant" | "tool" | "error";
  text: string;
  title?: string;
}

function pairSecretFromHash(): string | null {
  const parameters = new URLSearchParams(window.location.hash.replace(/^#/, ""));
  return parameters.get("pair");
}

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : "Unexpected error";
}

function objectPayload(event: SessionEvent): Record<string, unknown> {
  if (event.payload && typeof event.payload === "object") {
    return event.payload as Record<string, unknown>;
  }
  return {};
}

function timeline(events: SessionEvent[]): Block[] {
  const blocks: Block[] = [];
  for (const event of events) {
    const payload = objectPayload(event);
    if (event.type === "message.user") {
      blocks.push({ kind: "user", text: String(payload.text ?? "") });
    } else if (event.type === "message.delta") {
      const last = blocks.at(-1);
      if (last?.kind === "assistant") last.text += String(payload.delta ?? "");
      else blocks.push({ kind: "assistant", text: String(payload.delta ?? "") });
    } else if (event.type === "tool.started") {
      const item = (payload.item ?? payload) as Record<string, unknown>;
      blocks.push({
        kind: "tool",
        title: String(item.name ?? item.type ?? "Tool"),
        text: JSON.stringify(item.input ?? item, null, 2).slice(0, 2000),
      });
    } else if (event.type === "error" || event.type === "session.failed") {
      blocks.push({
        kind: "error",
        text: String(payload.message ?? payload.error ?? "The provider reported an error."),
      });
    }
  }
  return blocks;
}

export function App() {
  const initialSecret = useRef(pairSecretFromHash());
  const [device, setDevice] = useState<Me | null>(null);
  const [pairName, setPairName] = useState("Phone");
  const [pairing, setPairing] = useState(Boolean(initialSecret.current));
  const [checking, setChecking] = useState(true);
  const [error, setError] = useState("");

  const [providers, setProviders] = useState<ProviderInfo[]>([]);
  const [workspaces, setWorkspaces] = useState<Workspace[]>([]);
  const [sessions, setSessions] = useState<Session[]>([]);
  const [selectedID, setSelectedID] = useState<string>("");
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null);
  const [showCreate, setShowCreate] = useState(false);
  const [showSettings, setShowSettings] = useState(false);
  const [devices, setDevices] = useState<Device[]>([]);
  const [changes, setChanges] = useState<WorkspaceChanges | null>(null);

  const loadOverview = useCallback(async () => {
    const [providerList, workspaceList, sessionList] = await Promise.all([
      api<ProviderInfo[]>("/api/providers"),
      api<Workspace[]>("/api/workspaces"),
      api<Session[]>("/api/sessions"),
    ]);
    setProviders(providerList);
    setWorkspaces(workspaceList);
    setSessions(sessionList);
    setSelectedID((current) => current || sessionList[0]?.id || "");
  }, []);

  useEffect(() => {
    if (initialSecret.current) {
      setChecking(false);
      return;
    }
    api<Me>("/api/me")
      .then(setDevice)
      .catch(() => setPairing(true))
      .finally(() => setChecking(false));
  }, []);

  useEffect(() => {
    if (!device) return;
    loadOverview().catch((reason) => setError(messageOf(reason)));
  }, [device, loadOverview]);

  async function completePairing(event?: FormEvent) {
    event?.preventDefault();
    const secret = initialSecret.current;
    if (!secret) return;
    try {
      const result = await api<PairResult>("/api/pair", {
        method: "POST",
        body: JSON.stringify({ secret, name: pairName }),
      });
      initialSecret.current = null;
      history.replaceState(null, "", "/");
      setDevice({ deviceId: result.deviceId });
      setPairing(false);
    } catch (reason) {
      setError(messageOf(reason));
    }
  }

  useEffect(() => {
    if (!selectedID || !device) {
      setSnapshot(null);
      return;
    }
    let disposed = false;
    let socket: WebSocket | null = null;
    let reconnectTimer = 0;
    let attempts = 0;

    const applyEvent = (event: SessionEvent) => {
      setSnapshot((current) => {
        if (!current || current.events.some((item) => item.sequence === event.sequence)) return current;
        const events = [...current.events, event].slice(-400);
        let approvals = current.approvals;
        if (event.type === "approval.requested") {
          const approval = event.payload as Approval;
          approvals = [...approvals.filter((item) => item.id !== approval.id), approval];
        } else if (event.type === "approval.decided") {
          const decided = event.payload as Approval;
          approvals = approvals.map((item) => (item.id === decided.id ? decided : item));
        }
        return { ...current, events, approvals };
      });
    };

    const refresh = () =>
      api<Snapshot>(`/api/sessions/${selectedID}`)
        .then((value) => {
          if (!disposed) setSnapshot(value);
        })
        .catch(() => undefined);

    const connect = async () => {
      try {
        await refresh();
        if (disposed) return;
        const scheme = location.protocol === "https:" ? "wss:" : "ws:";
        socket = new WebSocket(`${scheme}//${location.host}/api/sessions/${selectedID}/events`);
        socket.onopen = () => {
          attempts = 0;
          setError("");
        };
        socket.onmessage = (message) => {
          const envelope = JSON.parse(message.data) as
            | { type: "snapshot"; data: Snapshot }
            | { type: "event"; data: SessionEvent };
          if (envelope.type === "snapshot") {
            setSnapshot(envelope.data);
            return;
          }
          applyEvent(envelope.data);
          if (["turn.completed", "approval.decided", "control.changed", "session.closed"].includes(envelope.data.type)) {
            window.setTimeout(refresh, 100);
          }
        };
        socket.onclose = () => {
          if (disposed) return;
          attempts += 1;
          reconnectTimer = window.setTimeout(connect, Math.min(8000, 500 * 2 ** attempts));
        };
      } catch {
        if (!disposed) reconnectTimer = window.setTimeout(connect, 1500);
      }
    };
    connect();
    return () => {
      disposed = true;
      window.clearTimeout(reconnectTimer);
      socket?.close();
    };
  }, [selectedID, device]);

  const lease = snapshot?.session.control;
  const holdsControl = Boolean(
    lease &&
      !lease.local &&
      lease.deviceId === device?.deviceId &&
      new Date(lease.expiresAt).getTime() > Date.now(),
  );

  useEffect(() => {
    if (!holdsControl || !selectedID) return;
    const interval = window.setInterval(() => {
      api<Session>(`/api/sessions/${selectedID}/control`, {
        method: "POST",
        body: JSON.stringify({ action: "renew" }),
      })
        .then((updated) => setSnapshot((current) => (current ? { ...current, session: updated } : current)))
        .catch(() => {
          setSnapshot((current) => (current ? { ...current, session: { ...current.session, control: undefined } } : current));
        });
    }, 25_000);
    return () => window.clearInterval(interval);
  }, [holdsControl, selectedID]);

  async function acquireControl() {
    if (!selectedID) return;
    const updated = await api<Session>(`/api/sessions/${selectedID}/control`, {
      method: "POST",
      body: JSON.stringify({ action: "acquire" }),
    });
    setSnapshot((current) => (current ? { ...current, session: updated } : current));
  }

  async function releaseControl() {
    if (!selectedID) return;
    await api(`/api/sessions/${selectedID}/control`, {
      method: "POST",
      body: JSON.stringify({ action: "release" }),
    });
    const updated = await api<Snapshot>(`/api/sessions/${selectedID}`);
    setSnapshot(updated);
  }

  async function resumeSession() {
    if (!selectedID) return;
    try {
      const updated = await api<Session>(`/api/sessions/${selectedID}/resume`, { method: "POST" });
      setSnapshot((current) => (current ? { ...current, session: updated } : current));
    } catch (reason) {
      setError(messageOf(reason));
    }
  }

  async function send(kind: string, payload: unknown): Promise<void> {
    if (!selectedID || !device) return;
    const currentLease = snapshot?.session.control;
    const terminalStillWritable =
      kind.startsWith("pty.") &&
      currentLease &&
      !currentLease.local &&
      currentLease.deviceId === device.deviceId &&
      new Date(currentLease.expiresAt).getTime() > Date.now() + 2000;
    if (!terminalStillWritable) await acquireControl();
    try {
      await api(`/api/sessions/${selectedID}/commands`, {
        method: "POST",
        body: JSON.stringify({ id: commandId(), kind, payload }),
      });
    } catch (reason) {
      if (reason instanceof APIError) setError(reason.message);
      throw reason;
    }
  }

  async function decide(approval: Approval, decision: "approve" | "deny") {
    await acquireControl();
    try {
      await api(`/api/approvals/${approval.id}/decision`, {
        method: "POST",
        body: JSON.stringify({ decision }),
      });
    } catch (reason) {
      setError(messageOf(reason));
    }
  }

  async function loadDevices() {
    setShowSettings(true);
    try {
      setDevices(await api<Device[]>("/api/devices"));
    } catch (reason) {
      setError(messageOf(reason));
    }
  }

  async function revoke(id: string) {
    await api(`/api/devices/${id}`, { method: "DELETE" });
    setDevices((current) => current.map((item) => (item.id === id ? { ...item, revoked: true } : item)));
  }

  async function showChanges() {
    if (!selectedID) return;
    try {
      setChanges(await api<WorkspaceChanges>(`/api/sessions/${selectedID}/changes`));
    } catch (reason) {
      setError(messageOf(reason));
    }
  }

  if (checking) return <div className="center-screen">Connecting to Phone Agent…</div>;
  if (pairing) {
    return (
      <main className="pair-screen">
        <div className="pair-card">
          <div className="brand-mark">&gt;_</div>
          <p className="eyebrow">PRIVATE RUNTIME</p>
          <h1>Pair this device</h1>
          {initialSecret.current ? (
            <form onSubmit={completePairing}>
              <p>This one-time link lets this browser control agents on your computer. Only continue on a device you trust.</p>
              <label>
                Device name
                <input value={pairName} onChange={(event) => setPairName(event.target.value)} maxLength={80} autoFocus />
              </label>
              <button className="primary wide" type="submit">
                Pair this phone
              </button>
            </form>
          ) : (
            <p>Open the time-limited link printed by <code>phone-agent pair</code> on the host computer.</p>
          )}
          {error && <div className="error-banner">{error}</div>}
        </div>
      </main>
    );
  }

  const activeWorkspace = workspaces.find((item) => item.id === snapshot?.session.workspaceId);
  return (
    <div className="app-shell">
      <header className="topbar">
        <button className="brand" onClick={() => setSelectedID("")} aria-label="Phone Agent home">
          <span className="brand-mark small">&gt;_</span>
          <span>Phone Agent</span>
        </button>
        <span className="connection-state"><i /> connected privately</span>
        <button className="icon-button" onClick={loadDevices} aria-label="Devices and security">Devices</button>
      </header>

      {error && (
        <div className="error-banner global">
          <span>{error}</span>
          <button onClick={() => setError("")}>Dismiss</button>
        </div>
      )}

      <div className="workspace-grid">
        <aside className={`session-sidebar ${selectedID ? "has-selection" : ""}`}>
          <div className="sidebar-heading">
            <div>
              <p className="eyebrow">SESSIONS</p>
              <h2>Your agents</h2>
            </div>
            <button className="square-button" onClick={() => setShowCreate(true)} aria-label="New session">+</button>
          </div>
          <div className="session-list">
            {sessions.map((session) => (
              <button
                className={`session-row ${session.id === selectedID ? "active" : ""}`}
                key={session.id}
                onClick={() => setSelectedID(session.id)}
              >
                <span className={`provider-dot ${session.provider}`} />
                <span className="session-copy">
                  <strong>{session.title}</strong>
                  <small>{session.provider} · {session.status.replace("_", " ")}</small>
                </span>
                <span className="chevron">›</span>
              </button>
            ))}
            {sessions.length === 0 && (
              <div className="empty-list">
                <p>No agent sessions yet.</p>
                <button className="primary" onClick={() => setShowCreate(true)}>Start your first agent</button>
              </div>
            )}
          </div>
        </aside>

        <main className="conversation-pane">
          {!snapshot ? (
            <div className="empty-conversation">
              <div className="orb">&gt;_</div>
              <h1>Your computer, within reach.</h1>
              <p>Choose a session or start a new Codex, Claude, or terminal session.</p>
            </div>
          ) : (
            <>
              <div className="session-header">
                <div>
                  <button className="mobile-back" onClick={() => setSelectedID("")}>‹ Sessions</button>
                  <p className="eyebrow">{snapshot.session.provider.toUpperCase()} · {snapshot.session.mode === "pty" ? "TERMINAL" : "STRUCTURED"}</p>
                  <h1>{snapshot.session.title}</h1>
                  <small>{activeWorkspace?.path ?? "Local workspace"}</small>
                </div>
                <div className="session-actions">
                  <span className={`status-pill ${snapshot.session.status}`}>{snapshot.session.status.replace("_", " ")}</span>
                  <button className="secondary changes-button" onClick={showChanges}>Changes</button>
                  {snapshot.session.providerSessionId &&
                    snapshot.capabilities.resume &&
                    ["interrupted", "failed", "closed"].includes(snapshot.session.status) && (
                      <button className="primary" onClick={resumeSession}>Resume</button>
                    )}
                  {holdsControl ? (
                    <button className="secondary" onClick={() => releaseControl().catch((reason) => setError(messageOf(reason)))}>
                      Release control
                    </button>
                  ) : (
                    <button className="secondary" onClick={() => acquireControl().catch((reason) => setError(messageOf(reason)))}>
                      Take control
                    </button>
                  )}
                </div>
              </div>

              {snapshot.session.control && !holdsControl && (
                <div className="control-notice">
                  {snapshot.session.control.local ? "The computer currently holds control." : "Another paired device currently holds control."} This device can watch, but cannot send input or decide approvals.
                </div>
              )}
              {!snapshot.session.control && (
                <div className="control-notice neutral">No device is controlling this session. Take control to write, resize, or approve actions.</div>
              )}

              {snapshot.session.mode === "pty" ? (
                <div className="terminal-pane">
                  <TerminalView
                    key={snapshot.session.id}
                    events={snapshot.events}
                    enabled={holdsControl}
                    sendInput={(data) => send("pty.input", { data })}
                    sendResize={(cols, rows) => send("pty.resize", { cols, rows })}
                  />
                  {!holdsControl && <div className="terminal-overlay">Read only · take control to type</div>}
                </div>
              ) : (
                <Conversation events={snapshot.events} approvals={snapshot.approvals} canDecide={holdsControl} onDecide={decide} />
              )}

              {snapshot.session.mode === "structured" && (
                <Composer
                  disabled={["failed", "closed", "interrupted"].includes(snapshot.session.status)}
                  running={snapshot.session.status === "running"}
                  onSend={(text) => send("turn", { text })}
                  onStop={() => send("interrupt", {})}
                />
              )}
            </>
          )}
        </main>
      </div>

      {showCreate && (
        <CreateSession
          providers={providers}
          workspaces={workspaces}
          onClose={() => setShowCreate(false)}
          onWorkspace={async (name, path) => {
            const workspace = await api<Workspace>("/api/workspaces", {
              method: "POST",
              body: JSON.stringify({ name, path }),
            });
            setWorkspaces((current) => [...current, workspace]);
            return workspace;
          }}
          onCreated={(session) => {
            setSessions((current) => [session, ...current]);
            setSelectedID(session.id);
            setShowCreate(false);
          }}
        />
      )}

      {showSettings && (
        <div className="modal-backdrop" onMouseDown={() => setShowSettings(false)}>
          <section className="modal" onMouseDown={(event) => event.stopPropagation()}>
            <div className="modal-heading">
              <div><p className="eyebrow">SECURITY</p><h2>Paired devices</h2></div>
              <button className="icon-button" onClick={() => setShowSettings(false)}>Close</button>
            </div>
            <p className="muted">Revoking a device cannot be undone. That browser must scan a new pairing link.</p>
            <div className="device-list">
              {devices.map((item) => (
                <div className="device-row" key={item.id}>
                  <div>
                    <strong>{item.name}</strong>
                    <small>{item.id === device?.deviceId ? "This device" : item.id}</small>
                  </div>
                  <span className={item.revoked ? "revoked" : "active-device"}>{item.revoked ? "revoked" : "active"}</span>
                  {!item.revoked && (
                    <button className="danger" onClick={() => revoke(item.id).catch((reason) => setError(messageOf(reason)))}>Revoke</button>
                  )}
                </div>
              ))}
            </div>
          </section>
        </div>
      )}

      {changes && (
        <div className="modal-backdrop" onMouseDown={() => setChanges(null)}>
          <section className="modal changes-modal" onMouseDown={(event) => event.stopPropagation()}>
            <div className="modal-heading">
              <div><p className="eyebrow">WORKSPACE</p><h2>Git changes</h2></div>
              <button className="icon-button" onClick={() => setChanges(null)}>Close</button>
            </div>
            {!changes.available ? (
              <p className="muted">{changes.reason}</p>
            ) : (
              <>
                <div className="change-files">
                  {changes.files.map((file) => (
                    <div key={file.path}><span>{file.status}</span><code>{file.path}</code></div>
                  ))}
                  {changes.files.length === 0 && <p className="muted">The working tree is clean.</p>}
                </div>
                {changes.diff && <pre className="diff-view">{changes.diff}</pre>}
                {changes.truncated && <div className="control-notice">The diff was truncated at 1 MiB.</div>}
              </>
            )}
          </section>
        </div>
      )}
    </div>
  );
}

function Conversation({
  events,
  approvals,
  canDecide,
  onDecide,
}: {
  events: SessionEvent[];
  approvals: Approval[];
  canDecide: boolean;
  onDecide: (approval: Approval, decision: "approve" | "deny") => void;
}) {
  const blocks = useMemo(() => timeline(events), [events]);
  const bottom = useRef<HTMLDivElement>(null);
  useEffect(() => bottom.current?.scrollIntoView({ block: "end" }), [blocks.length]);
  return (
    <div className="conversation-scroll">
      <div className="timeline">
        {blocks.length === 0 && <div className="quiet-start">This structured session is ready. Send a message below.</div>}
        {blocks.map((block, index) => (
          <article className={`message ${block.kind}`} key={`${index}-${block.kind}`}>
            <span className="message-role">{block.kind === "user" ? "You" : block.kind === "assistant" ? "Agent" : block.kind === "tool" ? "Tool" : "Error"}</span>
            {block.title && <strong>{block.title}</strong>}
            <div className="message-body">{block.text}</div>
          </article>
        ))}
        {approvals.map((approval) => (
          <article className={`approval-card ${approval.status}`} key={approval.id}>
            <div className="approval-heading">
              <span className="approval-icon">!</span>
              <div><p className="eyebrow">PERMISSION REQUEST</p><h3>{approval.title}</h3></div>
              <span className="status-pill waiting_approval">{approval.status}</span>
            </div>
            <pre>{JSON.stringify(approval.detail, null, 2)}</pre>
            {approval.status === "pending" && (
              <div className="approval-actions">
                <button className="danger" disabled={!canDecide} onClick={() => onDecide(approval, "deny")}>Deny</button>
                <button className="approve" disabled={!canDecide} onClick={() => onDecide(approval, "approve")}>Approve exactly this</button>
              </div>
            )}
          </article>
        ))}
        <div ref={bottom} />
      </div>
    </div>
  );
}

function Composer({
  disabled,
  running,
  onSend,
  onStop,
}: {
  disabled: boolean;
  running: boolean;
  onSend: (text: string) => Promise<void>;
  onStop: () => Promise<void>;
}) {
  const [text, setText] = useState("");
  const [sending, setSending] = useState(false);
  async function submit(event: FormEvent) {
    event.preventDefault();
    if (!text.trim() || sending || disabled) return;
    setSending(true);
    try {
      await onSend(text.trim());
      setText("");
    } catch {
      // The global error banner reports the failure. Keep the drafted text.
    } finally {
      setSending(false);
    }
  }
  return (
    <form className="composer" onSubmit={submit}>
      <textarea
        value={text}
        onChange={(event) => setText(event.target.value)}
        placeholder={disabled ? "This session has ended" : "Tell the agent what to do…"}
        rows={2}
        disabled={disabled}
        onKeyDown={(event) => {
          if (event.key === "Enter" && !event.shiftKey) {
            event.preventDefault();
            event.currentTarget.form?.requestSubmit();
          }
        }}
      />
      {running && <button type="button" className="stop" onClick={() => onStop().catch(() => undefined)}>Stop</button>}
      <button className="send" type="submit" disabled={disabled || sending || !text.trim()} aria-label="Send message">
        ↑
      </button>
    </form>
  );
}

function CreateSession({
  providers,
  workspaces,
  onClose,
  onWorkspace,
  onCreated,
}: {
  providers: ProviderInfo[];
  workspaces: Workspace[];
  onClose: () => void;
  onWorkspace: (name: string, path: string) => Promise<Workspace>;
  onCreated: (session: Session) => void;
}) {
  const available = providers.filter((item) => item.kind !== "pty" || item.capabilities.terminal);
  const [provider, setProvider] = useState<Provider>(available[0]?.kind ?? "mock");
  const [workspaceID, setWorkspaceID] = useState(workspaces[0]?.id ?? "");
  const [title, setTitle] = useState("");
  const [path, setPath] = useState("");
  const [name, setName] = useState("");
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);

  async function addWorkspace() {
    if (!path.trim()) return;
    try {
      const workspace = await onWorkspace(name.trim() || path.split("/").at(-1) || "Workspace", path.trim());
      setWorkspaceID(workspace.id);
      setPath("");
      setName("");
    } catch (reason) {
      setError(messageOf(reason));
    }
  }

  async function create(event: FormEvent) {
    event.preventDefault();
    if (!workspaceID) {
      setError("Register a workspace first.");
      return;
    }
    setSaving(true);
    try {
      const session = await api<Session>("/api/sessions", {
        method: "POST",
        body: JSON.stringify({ provider, workspaceId: workspaceID, title: title.trim() }),
      });
      onCreated(session);
    } catch (reason) {
      setError(messageOf(reason));
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="modal-backdrop" onMouseDown={onClose}>
      <section className="modal create-modal" onMouseDown={(event) => event.stopPropagation()}>
        <div className="modal-heading">
          <div><p className="eyebrow">NEW SESSION</p><h2>Choose how the agent runs</h2></div>
          <button className="icon-button" onClick={onClose}>Close</button>
        </div>
        <form onSubmit={create}>
          <label>
            Provider
            <select value={provider} onChange={(event) => setProvider(event.target.value as Provider)}>
              {available.map((item) => (
                <option key={item.kind} value={item.kind} disabled={item.kind !== "pty" && !item.capabilities.structured}>
                  {item.kind === "claude" ? "Claude Code" : item.kind === "codex" ? "Codex" : item.kind === "pty" ? "Terminal (PTY)" : "Mock agent (demo)"}
                </option>
              ))}
            </select>
          </label>
          <label>
            Workspace
            <select value={workspaceID} onChange={(event) => setWorkspaceID(event.target.value)}>
              <option value="">Select a registered directory…</option>
              {workspaces.map((item) => <option key={item.id} value={item.id}>{item.name} — {item.path}</option>)}
            </select>
          </label>
          <label>
            Session title
            <input value={title} onChange={(event) => setTitle(event.target.value)} placeholder="Optional" />
          </label>
          {workspaces.length === 0 && (
            <div className="inline-workspace">
              <p>Register a directory already present on the host. Nothing is uploaded from this phone.</p>
              <input value={name} onChange={(event) => setName(event.target.value)} placeholder="Workspace name" />
              <input value={path} onChange={(event) => setPath(event.target.value)} placeholder="/absolute/path/on/computer" />
              <button type="button" className="secondary" onClick={addWorkspace}>Add host directory</button>
            </div>
          )}
          {error && <div className="error-banner">{error}</div>}
          <button className="primary wide" type="submit" disabled={saving}>{saving ? "Starting…" : "Start session"}</button>
        </form>
      </section>
    </div>
  );
}
