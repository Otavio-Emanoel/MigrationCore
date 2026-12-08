"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { getRunEventsURL } from "@/lib/api";
import type { SSEEvent, SSEEventType } from "@/lib/types";

export type StreamConnectionState =
  | "idle"
  | "connecting"
  | "connected"
  | "reconnecting"
  | "closed";

const SSE_EVENT_TYPES: readonly SSEEventType[] = [
  "run.created",
  "run.state_changed",
  "stage.progress",
  "log.line",
  "case.completed",
  "iteration.scored",
  "healing.started",
  "healing.output",
  "healing.completed",
  "run.finished",
];

interface UseRunStreamOptions {
  enabled: boolean;
  onEvent?: (ev: SSEEvent) => void;
}

export function useRunStream(runId: string, options: UseRunStreamOptions) {
  const { enabled, onEvent } = options;
  const [events, setEvents] = useState<SSEEvent[]>([]);
  const [connectionState, setConnectionState] = useState<StreamConnectionState>(
    enabled ? "connecting" : "closed",
  );
  const [lastSeq, setLastSeq] = useState<number>(0);

  const onEventRef = useRef(onEvent);
  const lastSeqRef = useRef<number>(0);
  const retryAttemptRef = useRef<number>(0);
  const closedByTerminalRef = useRef<boolean>(false);

  useEffect(() => {
    onEventRef.current = onEvent;
  }, [onEvent]);

  const [reconnectTick, setReconnectTick] = useState(0);
  const reconnect = useCallback(() => {
    closedByTerminalRef.current = false;
    retryAttemptRef.current = 0;
    setReconnectTick((n) => n + 1);
  }, []);

  useEffect(() => {
    if (!runId || !enabled) {
      setConnectionState("closed");
      return;
    }

    let disposed = false;
    let source: EventSource | null = null;
    let retryTimer: ReturnType<typeof setTimeout> | null = null;
    closedByTerminalRef.current = false;

    const connect = () => {
      if (disposed || closedByTerminalRef.current) {
        return;
      }
      setConnectionState(lastSeqRef.current > 0 ? "reconnecting" : "connecting");
      const url = getRunEventsURL(runId, lastSeqRef.current);
      const es = new EventSource(url);
      source = es;

      es.onopen = () => {
        if (disposed) {
          return;
        }
        retryAttemptRef.current = 0;
        setConnectionState("connected");
      };

      const handleTypedEvent = (eventType: SSEEventType) => (rawEvent: Event) => {
        if (disposed) {
          return;
        }
        const msg = rawEvent as MessageEvent<string>;
        let parsed: Record<string, unknown> = {};
        try {
          parsed = JSON.parse(msg.data) as Record<string, unknown>;
        } catch {
          parsed = { raw: msg.data };
        }

        const seqFromPayload =
          typeof parsed.seq === "number" ? parsed.seq : Number(msg.lastEventId || 0);
        const seq = Number.isFinite(seqFromPayload) && seqFromPayload > 0
          ? seqFromPayload
          : lastSeqRef.current + 1;

        if (seq > lastSeqRef.current) {
          lastSeqRef.current = seq;
          setLastSeq(seq);
        }

        const iteration =
          typeof parsed.iteration === "number" ? parsed.iteration : 0;
        const ts =
          typeof parsed.ts === "string" ? parsed.ts : new Date().toISOString();

        const item: SSEEvent = {
          seq,
          type: eventType,
          run_id: typeof parsed.run_id === "string" ? parsed.run_id : runId,
          iteration,
          ts,
          data: parsed,
        };

        setEvents((prev) => {
          if (prev.some((existing) => existing.seq === item.seq)) {
            return prev;
          }
          const next = [...prev, item];
          return next.length > 500 ? next.slice(next.length - 500) : next;
        });

        onEventRef.current?.(item);

        if (eventType === "run.finished") {
          closedByTerminalRef.current = true;
          es.close();
          setConnectionState("closed");
        }
      };

      for (const evType of SSE_EVENT_TYPES) {
        es.addEventListener(evType, handleTypedEvent(evType));
      }

      es.onerror = () => {
        es.close();
        if (disposed || closedByTerminalRef.current) {
          return;
        }
        setConnectionState("reconnecting");
        const attempt = retryAttemptRef.current;
        retryAttemptRef.current = Math.min(attempt + 1, 5);
        const delayMS = Math.min(1000 * Math.pow(2, attempt), 10_000);
        retryTimer = setTimeout(connect, delayMS);
      };
    };

    connect();

    return () => {
      disposed = true;
      if (retryTimer !== null) {
        clearTimeout(retryTimer);
      }
      source?.close();
    };
  }, [runId, enabled, reconnectTick]);

  return { events, connectionState, lastSeq, reconnect };
}
