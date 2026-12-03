import { useEffect, useRef } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { render } from "../../test/render";
import { useXterm, type TerminalTicket } from "./xterm";

const sockets: { closed: boolean }[] = [];

class FakeSocket {
  static OPEN = 1;
  readyState = 0;
  binaryType = "";
  onmessage: unknown = null;
  onclose: unknown = null;
  state = { closed: false };
  constructor() {
    sockets.push(this.state);
  }
  send() {}
  close() {
    this.state.closed = true;
  }
}

type Pending = { promise: Promise<TerminalTicket>; resolve: (t: TerminalTicket) => void };
let tickets: Pending[] = [];
const api: { current: ReturnType<typeof useXterm> | null } = { current: null };

function Term() {
  const host = useRef<HTMLDivElement>(null);
  const xt = useXterm(host, ask);
  useEffect(() => {
    api.current = xt;
  });
  return <div ref={host} style={{ width: 400, height: 200 }} />;
}

function ask() {
  let resolve!: (t: TerminalTicket) => void;
  const promise = new Promise<TerminalTicket>((r) => (resolve = r));
  tickets.push({ promise, resolve });
  return promise;
}

const ticket = { ticket: "t", path: "/api/v1/terminal" };

beforeEach(() => {
  sockets.length = 0;
  tickets = [];
  vi.stubGlobal("WebSocket", FakeSocket);
});
afterEach(() => vi.unstubAllGlobals());

describe("useXterm", () => {
  it("opens one live socket when connect is pressed twice", async () => {
    await using _screen = await render(<Term />);
    const first = api.current!.connect();
    await vi.waitFor(() => expect(tickets).toHaveLength(1));
    const second = api.current!.connect();
    await vi.waitFor(() => expect(tickets).toHaveLength(2));
    tickets[1]!.resolve(ticket);
    tickets[0]!.resolve(ticket);
    await Promise.all([first, second]);
    expect(sockets.filter((s) => !s.closed)).toHaveLength(1);
  });

  it("opens no socket when the page is gone before the ticket arrives", async () => {
    const screen = await render(<Term />);
    const pending = api.current!.connect();
    await vi.waitFor(() => expect(tickets).toHaveLength(1));
    await screen[Symbol.asyncDispose]();
    tickets[0]!.resolve(ticket);
    await pending;
    expect(sockets.filter((s) => !s.closed)).toHaveLength(0);
  });
});
