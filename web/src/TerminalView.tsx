import { useEffect, useRef } from "react";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import type { SessionEvent } from "./types";

interface Props {
  events: SessionEvent[];
  enabled: boolean;
  sendInput: (data: string) => Promise<void>;
  sendResize: (cols: number, rows: number) => Promise<void>;
}

function base64(data: string): string {
  const bytes = new TextEncoder().encode(data);
  let binary = "";
  for (const value of bytes) binary += String.fromCharCode(value);
  return btoa(binary);
}

function decodeBase64(data: string): Uint8Array {
  const binary = atob(data);
  const bytes = new Uint8Array(binary.length);
  for (let index = 0; index < binary.length; index += 1) {
    bytes[index] = binary.charCodeAt(index);
  }
  return bytes;
}

export function TerminalView({ events, enabled, sendInput, sendResize }: Props) {
  const host = useRef<HTMLDivElement>(null);
  const terminal = useRef<Terminal | null>(null);
  const fit = useRef<FitAddon | null>(null);
  const seen = useRef(0);
  const enabledRef = useRef(enabled);
  const sendInputRef = useRef(sendInput);
  const sendResizeRef = useRef(sendResize);
  const pending = useRef(Promise.resolve());

  enabledRef.current = enabled;
  sendInputRef.current = sendInput;
  sendResizeRef.current = sendResize;

  useEffect(() => {
    if (!host.current) return;
    const instance = new Terminal({
      cursorBlink: true,
      convertEol: true,
      fontFamily: '"SFMono-Regular", Consolas, "Liberation Mono", monospace',
      fontSize: 13,
      theme: {
        background: "#0b0f13",
        foreground: "#dce4dc",
        cursor: "#8be0b0",
        selectionBackground: "#345348",
      },
    });
    const fitAddon = new FitAddon();
    instance.loadAddon(fitAddon);
    instance.open(host.current);
    fitAddon.fit();
    terminal.current = instance;
    fit.current = fitAddon;

    const dataDisposable = instance.onData((data) => {
      if (!enabledRef.current) return;
      pending.current = pending.current
        .then(() => sendInputRef.current(base64(data)))
        .catch(() => undefined);
    });
    const resizeDisposable = instance.onResize(({ cols, rows }) => {
      if (!enabledRef.current) return;
      pending.current = pending.current
        .then(() => sendResizeRef.current(cols, rows))
        .catch(() => undefined);
    });
    const observer = new ResizeObserver(() => {
      window.requestAnimationFrame(() => {
        try {
          fitAddon.fit();
        } catch {
          // The terminal can be hidden while the view switches sessions.
        }
      });
    });
    observer.observe(host.current);
    return () => {
      observer.disconnect();
      dataDisposable.dispose();
      resizeDisposable.dispose();
      instance.dispose();
    };
  }, []);

  useEffect(() => {
    for (const event of events) {
      if (event.sequence <= seen.current) continue;
      seen.current = event.sequence;
      if (event.type !== "pty.output") continue;
      const payload = event.payload as { data?: string };
      if (payload.data) terminal.current?.write(decodeBase64(payload.data));
    }
  }, [events]);

  return <div className="terminal-shell" ref={host} aria-label="Interactive terminal" />;
}
