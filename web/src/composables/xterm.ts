import { FitAddon } from "@xterm/addon-fit";
import { Terminal } from "@xterm/xterm";
import "@xterm/xterm/css/xterm.css";
import { useEffect, useRef, useState, type RefObject } from "react";
import { describeError } from "@/composables/feedback";
import { socketProtocols } from "@/api/csrf";
import { withNode } from "@/composables/node";
import { withSudo } from "@/composables/sudo";
import { t } from "@/i18n";
import { nextTick, useNowUntil } from "@/lib/hooks";

const encoder = new TextEncoder();
import { session, useSession } from "@/session";

export interface TerminalTicket {
  ticket: string;
  path: string;
}

export type TerminalState = "gate" | "connecting" | "live" | "closed";

const terminalTheme = {
  background: "#0a0a0a",
  foreground: "#e5e5e5",
  cursor: "#e5e5e5",
  selectionBackground: "#404040",
};

export function createTerminal(opts: { cursorBlink?: boolean; disableStdin?: boolean } = {}) {
  return new Terminal({
    fontFamily: "'Geist Mono Variable', ui-monospace, monospace",
    fontSize: 13,
    lineHeight: 1.25,
    cursorBlink: opts.cursorBlink ?? true,
    disableStdin: opts.disableStdin ?? false,
    scrollback: 5000,
    theme: terminalTheme,
  });
}

function sudoLeft(until: number, now: number) {
  return Math.max(0, until - now);
}

function clockText(left: number) {
  const s = Math.floor(left / 1000);
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

function useSudoClock() {
  const { sudoUntil } = useSession();
  const now = useNowUntil(sudoUntil);
  const left = sudoLeft(sudoUntil, now);
  return { left, text: clockText(left) };
}

export function useXterm(host: RefObject<HTMLElement | null>, open: () => Promise<TerminalTicket>) {
  const [state, setStateValue] = useState<TerminalState>("gate");
  const [recording, setRecording] = useState("");
  const [failure, setFailureValue] = useState("");
  const [size, setSize] = useState({ cols: 0, rows: 0 });
  const sudo = useSudoClock();
  const term = useRef<Terminal | undefined>(undefined);
  const fit = useRef<FitAddon | undefined>(undefined);
  const ws = useRef<WebSocket | null>(null);
  const observer = useRef<ResizeObserver | null>(null);
  const live = useRef({ state: "gate" as TerminalState, failure: "", recording: "" });
  const attempt = useRef(0);

  function setState(v: TerminalState) {
    live.current.state = v;
    setStateValue(v);
  }

  function setFailure(v: string) {
    live.current.failure = v;
    setFailureValue(v);
  }

  function dim(line: string) {
    const tm = term.current;
    if (!tm) return;
    tm.write(`${tm.buffer.active.cursorX > 0 ? "\r\n" : ""}\x1b[90m${line}\x1b[0m\r\n`);
  }

  function sendResize() {
    const tm = term.current;
    if (!tm) return;
    setSize({ cols: tm.cols, rows: tm.rows });
    if (ws.current?.readyState === WebSocket.OPEN)
      ws.current.send(JSON.stringify({ type: "resize", cols: tm.cols, rows: tm.rows }));
  }

  function refit() {
    if (!host.current?.offsetWidth) return;
    fit.current?.fit();
    sendResize();
  }

  function setup() {
    if (term.current || !host.current) return;
    const tm = createTerminal();
    const addon = new FitAddon();
    tm.loadAddon(addon);
    tm.open(host.current);
    tm.onData((d) => {
      if (ws.current?.readyState === WebSocket.OPEN) ws.current.send(encoder.encode(d));
    });
    fit.current = addon;
    observer.current = new ResizeObserver(refit);
    observer.current.observe(host.current);
    addon.fit();
    term.current = tm;
    void document.fonts.ready.then(() => {
      if (term.current === tm) refit();
    });
  }

  function disconnect() {
    attempt.current++;
    const sock = ws.current;
    if (!sock) return;
    sock.onclose = null;
    sock.close();
    ws.current = null;
  }

  async function connect() {
    disconnect();
    const my = attempt.current;
    const stale = () => my !== attempt.current;
    setFailure("");
    setState("connecting");
    await nextTick();
    if (stale()) return;
    setup();
    const tm = term.current;
    if (!tm) return;
    try {
      const res = await withSudo(open);
      if (stale()) return;
      const proto = location.protocol === "https:" ? "wss" : "ws";
      const socket = new WebSocket(
        `${proto}://${location.host}${withNode(`${res.path}?ticket=${encodeURIComponent(res.ticket)}&cols=${tm.cols}&rows=${tm.rows}`)}`,
        socketProtocols(),
      );
      socket.binaryType = "arraybuffer";
      ws.current = socket;
      socket.onmessage = (ev) => {
        if (ev.data instanceof ArrayBuffer) {
          tm.write(new Uint8Array(ev.data));
          return;
        }
        let m: { type: string; code?: number; message?: string; recording?: string };
        try {
          m = JSON.parse(ev.data as string) as typeof m;
        } catch {
          return;
        }
        if (m.type === "ready") {
          setState("live");
          live.current.recording = m.recording ?? "";
          setRecording(live.current.recording);
          tm.reset();
          tm.write("\x1b[?25h");
          tm.focus();
          sendResize();
        } else if (m.type === "exit") {
          dim(t("terminal.exited", { code: m.code ?? 0 }));
        } else if (m.type === "error") {
          setFailure(m.message ?? "");
          dim(m.message ?? "");
        }
      };
      socket.onclose = () => {
        if (ws.current !== socket) return;
        ws.current = null;
        if (live.current.state === "connecting" && !live.current.failure)
          setFailure(t("terminal.failed"));
        setState("closed");
        tm.write("\x1b[?25l");
        dim(
          live.current.recording
            ? t("terminal.closedRec", { id: live.current.recording })
            : t("terminal.closed"),
        );
      };
    } catch (err) {
      if (stale()) return;
      const message = describeError(err);
      setFailure(message);
      const next = sudoLeft(session().sudoUntil, Date.now()) > 0 ? "closed" : "gate";
      setState(next);
      if (next === "closed") dim(message);
    }
  }

  function paste(text: string) {
    if (ws.current?.readyState !== WebSocket.OPEN) return false;
    ws.current.send(encoder.encode(text));
    term.current?.focus();
    return true;
  }

  useEffect(
    () => () => {
      attempt.current++;
      const sock = ws.current;
      if (sock) {
        sock.onclose = null;
        sock.close();
        ws.current = null;
      }
      observer.current?.disconnect();
      term.current?.dispose();
      term.current = undefined;
    },
    [],
  );

  return {
    state,
    recording,
    failure,
    size,
    sudoLeft: sudo.left,
    sudoText: sudo.text,
    connect,
    disconnect,
    paste,
    refit,
    focus: () => term.current?.focus(),
  };
}
