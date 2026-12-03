import { useTranslation } from "react-i18next";
import { useEffect, useEffectEvent, useRef, useState } from "react";
import { nextTick } from "@/lib/hooks";
import { Download, Pause, Play, RotateCcw } from "lucide-react";
import type { Terminal } from "@xterm/xterm";
import { getTerminalRecording, type Recording } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Spinner } from "@/components/kit/spinner";
import { formatDate } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { createTerminal } from "@/composables/xterm";

interface Frame {
  at: number;
  kind: string;
  data: string;
}
type Props = {
  recording?: Recording;
} & { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function RecordingPlayer({ recording, open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const maxIdle = 2;
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [frames, setFrames] = useState<Frame[]>([]);
  const [raw, setRaw] = useState("");
  const total = frames.at(-1)?.at ?? 0;
  const [pos, setPos] = useState(0);
  const [playing, setPlaying] = useState(false);
  const [speed, setSpeed] = useState(1);
  const speedOptions = [1, 2, 4].map((v) => ({
    value: v,
    label: `${v}×`,
  }));
  const host = useRef<HTMLDivElement | null>(null);
  const eng = useRef({
    index: 0,
    raf: 0,
    last: 0,
    pos: 0,
    playing: false,
    speed: 1,
    frames: [] as Frame[],
    term: undefined as Terminal | undefined,
  });
  function parse(text: string) {
    const lines = text.split("\n").filter(Boolean);
    const out: Frame[] = [];
    let prev = 0;
    let at = 0;
    for (const line of lines.slice(1)) {
      try {
        const [time, kind, data] = JSON.parse(line) as [number, string, string];
        at += Math.min(time - prev, maxIdle);
        prev = time;
        out.push({
          at,
          kind,
          data,
        });
      } catch {
        continue;
      }
    }
    return out;
  }
  function mmss(sec: number) {
    const s = Math.floor(sec);
    return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
  }
  function endOf() {
    return eng.current.frames.at(-1)?.at ?? 0;
  }
  function movePos(to: number) {
    eng.current.pos = to;
    setPos(to);
  }
  function setRunning(v: boolean) {
    eng.current.playing = v;
    setPlaying(v);
  }
  function reset() {
    const e = eng.current;
    const tm = e.term;
    if (!tm) return;
    tm.reset();
    tm.resize(recording?.cols || 80, recording?.rows || 24);
    e.index = 0;
  }
  function apply(f: Frame) {
    const tm = eng.current.term;
    if (!tm) return;
    if (f.kind === "o") tm.write(f.data);
    else if (f.kind === "r") {
      const [c, r] = f.data.split("x").map(Number);
      if (c && r) tm.resize(c, r);
    }
  }
  function advance(to: number) {
    const e = eng.current;
    while (e.index < e.frames.length && e.frames[e.index]!.at <= to) apply(e.frames[e.index++]!);
  }
  function tick(now: number) {
    const e = eng.current;
    const end = endOf();
    movePos(Math.min(end, e.pos + ((now - e.last) / 1000) * e.speed));
    e.last = now;
    advance(e.pos);
    if (e.pos >= end) {
      setRunning(false);
      return;
    }
    e.raf = requestAnimationFrame(tick);
  }
  function play() {
    const e = eng.current;
    if (e.pos >= endOf()) seek(0);
    setRunning(true);
    e.last = performance.now();
    e.raf = requestAnimationFrame(tick);
  }
  function pause() {
    setRunning(false);
    cancelAnimationFrame(eng.current.raf);
  }
  function seek(to: number) {
    const was = eng.current.playing;
    pause();
    reset();
    movePos(to);
    advance(to);
    if (was && to < endOf()) play();
  }
  function changeSpeed(v: number) {
    eng.current.speed = v;
    setSpeed(v);
  }
  async function load(rec: Recording, alive: () => boolean) {
    const e = eng.current;
    setLoading(true);
    setError("");
    e.frames = [];
    setFrames([]);
    movePos(0);
    try {
      const res = await withSudo(() =>
        getTerminalRecording({
          path: {
            id: rec.id,
          },
          parseAs: "text",
        }),
      );
      if (!alive()) return;
      const text = res.data as unknown as string;
      const parsed = parse(text);
      setRaw(text);
      e.frames = parsed;
      setFrames(parsed);
      await nextTick();
      if (!alive()) return;
      if (!e.term && host.current) {
        const tm = createTerminal({
          cursorBlink: false,
          disableStdin: true,
        });
        tm.open(host.current);
        e.term = tm;
      }
      reset();
      play();
    } catch (err) {
      if (alive()) setError(describeError(err));
    } finally {
      if (alive()) setLoading(false);
    }
  }
  function download() {
    if (!recording || !raw) return;
    const url = URL.createObjectURL(
      new Blob([raw], {
        type: "application/x-asciicast",
      }),
    );
    const a = document.createElement("a");
    a.href = url;
    a.download = `${recording.id}.cast`;
    a.click();
    URL.revokeObjectURL(url);
  }
  const start = useEffectEvent((alive: () => boolean) => {
    if (recording) void load(recording, alive);
  });
  const stop = useEffectEvent(() => {
    pause();
    eng.current.term?.dispose();
    eng.current.term = undefined;
  });
  useEffect(() => {
    if (!open) return;
    let alive = true;
    start(() => alive);
    return () => {
      alive = false;
      stop();
    };
  }, [open]);
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="lg">
        <SheetHeader>
          <SheetTitle className="font-mono">
            {recording?.actor || "—"}
            {" · "}
            {recording?.target}
          </SheetTitle>
          <SheetDescription>
            {recording
              ? `${formatDate(recording.started_at)} · ${recording.shell ?? ""} · ${recording.cols}×${recording.rows}`
              : ""}
          </SheetDescription>
        </SheetHeader>
        <SheetBody className="gap-3 p-5">
          {error ? <ErrorAlert>{error}</ErrorAlert> : null}
          <div className="relative min-h-[240px] overflow-auto rounded-lg bg-terminal p-3">
            <div ref={host} className="w-fit" />
            {loading ? (
              <div className="absolute inset-0 flex items-center justify-center">
                <Spinner className="text-muted-foreground" />
              </div>
            ) : null}
          </div>
          <div className="flex flex-wrap items-center gap-3">
            {playing ? (
              <Button
                size="icon"
                variant="outline"
                aria-label={t("terminal.player.pause")}
                onClick={pause}
              >
                <Pause />
              </Button>
            ) : (
              <Button
                size="icon"
                variant="outline"
                aria-label={t("terminal.player.play")}
                disabled={!frames.length}
                onClick={play}
              >
                <Play />
              </Button>
            )}
            <Button
              size="icon"
              variant="ghost"
              aria-label={t("terminal.player.restart")}
              disabled={!frames.length}
              onClick={() => {
                seek(0);
              }}
            >
              <RotateCcw />
            </Button>
            <input
              type="range"
              min={0}
              max={total}
              step="0.1"
              value={pos}
              aria-label={t("terminal.player.position")}
              onChange={(e) => {
                seek(Number(e.target.value));
              }}
              className="accent-primary min-w-[160px] flex-1"
            />
            <span className="text-muted-foreground font-mono text-xs tabular-nums">
              {mmss(pos)}
              {" / "}
              {mmss(total)}
            </span>
            <SegmentedControl value={speed} onValueChange={changeSpeed} options={speedOptions} />
            <Button variant="outline" disabled={!raw} onClick={download}>
              <Download />
              .cast
            </Button>
          </div>
        </SheetBody>
      </SheetContent>
    </Sheet>
  );
}
