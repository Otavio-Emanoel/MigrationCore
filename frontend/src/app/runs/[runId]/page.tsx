"use client";

import Link from "next/link";
import { useParams } from "next/navigation";
import { useCallback, useEffect, useRef, useState } from "react";
import {
  AlertCircle,
  ArrowLeft,
  ChevronDown,
  ChevronUp,
  OctagonX,
  Radio,
  Wrench,
} from "lucide-react";
import { ParityGauge } from "@/components/ParityGauge";
import { StateStepper } from "@/components/StateStepper";
import { StatusBadge } from "@/components/StatusBadge";
import { useRunStream } from "@/hooks/useRunStream";
import {
  ApiError,
  cancelRun,
  getConfig,
  getIterationReport,
  getRun,
} from "@/lib/api";
import {
  formatDurationMs,
  formatScore,
  formatTimestamp,
  shortId,
  shortSha,
} from "@/lib/format";
import {
  TERMINAL_STATES,
  type CaseParityResult,
  type ParityReport,
  type RunDetail,
  type SSEEvent,
} from "@/lib/types";

type LogFilter = "all" | "state" | "validator" | "healing" | "logs";

function summarizeSideEffects(c: CaseParityResult): {
  ok: boolean;
  label: string;
} {
  const failing: string[] = [];
  if (!c.side_effects.postgres.matched) failing.push("PG");
  if (!c.side_effects.sqs.matched) {
    const hasDLQ = c.side_effects.sqs.queue_diffs.some(
      (q) => q.target_dlq_count > 0,
    );
    failing.push(hasDLQ ? "SQS DLQ" : "SQS");
  }
  if (!c.side_effects.s3.matched) failing.push("S3");
  if (!c.side_effects.dynamodb.matched) failing.push("DDB");
  if (failing.length === 0) {
    return { ok: true, label: "OK" };
  }
  return { ok: false, label: failing.join(", ") };
}

function classifySSEEvent(ev: SSEEvent): LogFilter {
  if (ev.type === "run.created" || ev.type === "run.state_changed" || ev.type === "run.finished") {
    return "state";
  }
  if (ev.type === "healing.started" || ev.type === "healing.output" || ev.type === "healing.completed") {
    return "healing";
  }
  if (ev.type === "stage.progress" || ev.type === "case.completed" || ev.type === "iteration.scored") {
    return "validator";
  }
  return "logs";
}

function formatSSEMessage(ev: SSEEvent): string {
  const d = ev.data;
  switch (ev.type) {
    case "run.state_changed":
      return `${String(d.from_state ?? "")} -> ${String(d.to_state ?? "")} (${String(d.reason ?? "")})`;
    case "stage.progress":
      return `[${String(d.stage ?? "stage")}] ${String(d.message ?? "")}`;
    case "case.completed":
      return `${String(d.case_id ?? "")} ${Boolean(d.passed) ? "PASS" : "FAIL"} (${Number(d.case_score ?? 0).toFixed(1)}%)`;
    case "iteration.scored":
      return `Iteration #${ev.iteration} scored ${Number(d.parity_score ?? 0).toFixed(2)}% (blocking=${String(d.blocking_mismatches ?? 0)})`;
    case "healing.started":
      return `Healing attempt #${String(d.attempt_number ?? "")} started (${String(d.provider ?? "")}/${String(d.model ?? "")})`;
    case "healing.output":
      return `[${String(d.stream ?? "cli")}] ${String(d.line ?? "")}`;
    case "healing.completed":
      return `Attempt #${String(d.attempt_number ?? "")} -> ${String(d.status ?? "")}`;
    case "log.line":
      return `[${String(d.source ?? "log")}] ${String(d.line ?? "")}`;
    case "run.finished":
      return `Run finished: ${String(d.final_status ?? "")} (best=${Number(d.best_parity_score ?? 0).toFixed(2)}%)`;
    default:
      return JSON.stringify(d);
  }
}

export default function RunBreakdownPage() {
  const params = useParams<{ runId: string }>();
  const runId = params.runId;

  const [run, setRun] = useState<RunDetail | null>(null);
  const [selectedIter, setSelectedIter] = useState<number>(0);
  const [report, setReport] = useState<ParityReport | null>(null);
  const [minThreshold, setMinThreshold] = useState<number>(98.0);

  const [onlyFailed, setOnlyFailed] = useState(false);
  const [logFilter, setLogFilter] = useState<LogFilter>("all");
  const [showTransitions, setShowTransitions] = useState(false);
  const [showInfraLogs, setShowInfraLogs] = useState(false);
  const [autoScrollLogs, setAutoScrollLogs] = useState(true);
  const [aborting, setAborting] = useState(false);
  const [loading, setLoading] = useState(true);
  const [errorBanner, setErrorBanner] = useState<string | null>(null);

  const selectedIterRef = useRef<number>(0);
  const logBoxRef = useRef<HTMLDivElement | null>(null);

  const fetchRunAndReport = useCallback(
    async (explicitIter?: number) => {
      try {
        const [detail, cfgRes] = await Promise.all([
          getRun(runId),
          getConfig().catch(() => null),
        ]);
        if (cfgRes) {
          setMinThreshold(cfgRes.parsed.min_parity_score);
        }
        setRun(detail);

        const latestIter =
          detail.iterations.length > 0
            ? detail.iterations[detail.iterations.length - 1]!.iteration_number
            : 0;
        const targetIter = explicitIter ?? (selectedIterRef.current || latestIter);

        if (targetIter > 0) {
          selectedIterRef.current = targetIter;
          setSelectedIter(targetIter);
          try {
            const rep = await getIterationReport(runId, targetIter);
            setReport(rep);
          } catch {
            setReport(null);
          }
        }
        setErrorBanner(null);
      } catch (err) {
        setErrorBanner(
          err instanceof Error ? err.message : "Failed to load run details",
        );
      } finally {
        setLoading(false);
      }
    },
    [runId],
  );

  useEffect(() => {
    void fetchRunAndReport();
  }, [fetchRunAndReport]);

  const isTerminal = run ? TERMINAL_STATES.has(run.status) : false;

  const { events, connectionState } = useRunStream(runId, {
    enabled: Boolean(runId),
    onEvent: (ev) => {
      if (
        ev.type === "run.state_changed" ||
        ev.type === "iteration.scored" ||
        ev.type === "healing.completed" ||
        ev.type === "run.finished"
      ) {
        const iterNum = ev.iteration > 0 ? ev.iteration : undefined;
        void fetchRunAndReport(
          ev.type === "iteration.scored" ? iterNum : undefined,
        );
      }
    },
  });

  useEffect(() => {
    if (autoScrollLogs && logBoxRef.current) {
      logBoxRef.current.scrollTop = logBoxRef.current.scrollHeight;
    }
  }, [events, autoScrollLogs]);

  const handleSelectIteration = async (iterNum: number) => {
    selectedIterRef.current = iterNum;
    setSelectedIter(iterNum);
    try {
      const rep = await getIterationReport(runId, iterNum);
      setReport(rep);
    } catch (err) {
      setErrorBanner(
        err instanceof Error ? err.message : "Failed to load iteration report",
      );
    }
  };

  const handleAbort = async () => {
    setAborting(true);
    setErrorBanner(null);
    try {
      await cancelRun(runId);
      await fetchRunAndReport();
    } catch (err) {
      if (err instanceof ApiError) {
        setErrorBanner(`${err.problem.error_code}: ${err.problem.detail}`);
      } else {
        setErrorBanner(
          err instanceof Error ? err.message : "Failed to abort run",
        );
      }
    } finally {
      setAborting(false);
    }
  };

  const displayedCases = (report?.cases ?? []).filter((c) =>
    onlyFailed ? !c.passed : true,
  );

  const displayedEvents = events.filter((ev) =>
    logFilter === "all" ? true : classifySSEEvent(ev) === logFilter,
  );

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div className="space-y-1">
          <div className="flex flex-wrap items-center gap-3 text-xs text-slate-400">
            <Link
              href="/"
              className="inline-flex items-center gap-1 hover:text-slate-100 transition-colors"
            >
              <ArrowLeft className="w-3.5 h-3.5" aria-hidden="true" />
              <span>Runs</span>
            </Link>
            <span>/</span>
            <code className="font-mono text-slate-300">{runId}</code>
          </div>
          <div className="flex flex-wrap items-center gap-3">
            <h1 className="text-xl sm:text-2xl font-bold tracking-tight text-slate-100">
              Parity Score Breakdown
            </h1>
            {run && <StatusBadge status={run.status} />}
            <span
              className={`inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-full border text-[11px] font-mono ${
                connectionState === "connected"
                  ? "border-emerald-500/35 bg-emerald-950/40 text-emerald-200"
                  : connectionState === "closed"
                    ? "border-slate-700 bg-slate-900 text-slate-400"
                    : "border-sky-500/35 bg-sky-950/40 text-sky-200"
              }`}
            >
              <Radio className="w-3 h-3" aria-hidden="true" />
              <span>SSE: {connectionState}</span>
            </span>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <Link
            href={`/runs/${encodeURIComponent(runId)}/healing`}
            className="inline-flex items-center gap-2 px-3.5 py-2 rounded-lg border border-slate-700 bg-slate-900 hover:bg-slate-800 text-xs font-medium text-slate-200 transition-colors"
          >
            <Wrench className="w-4 h-4 text-amber-300" aria-hidden="true" />
            <span>
              Self-Healing Timeline ({run?.healing_attempts_count ?? 0}/
              {run?.max_healing_attempts ?? 0})
            </span>
          </Link>

          {run && !isTerminal && (
            <button
              type="button"
              onClick={() => void handleAbort()}
              disabled={aborting}
              className="inline-flex items-center gap-2 px-3.5 py-2 rounded-lg border border-rose-500/45 bg-rose-950/60 hover:bg-rose-900/70 text-xs font-semibold text-rose-100 disabled:opacity-50 transition-colors"
            >
              <OctagonX className="w-4 h-4" aria-hidden="true" />
              <span>{aborting ? "Aborting…" : "Abort Run"}</span>
            </button>
          )}
        </div>
      </div>

      {errorBanner && (
        <div
          role="alert"
          className="rounded-xl border border-rose-500/45 bg-rose-950/50 px-4 py-3 text-sm text-rose-100 flex items-start gap-2.5"
        >
          <AlertCircle className="w-4 h-4 text-rose-300 shrink-0 mt-0.5" aria-hidden="true" />
          <span>{errorBanner}</span>
        </div>
      )}

      {run?.error_message && (
        <div
          role="alert"
          className="rounded-xl border border-rose-500/40 bg-rose-950/35 px-4 py-3 text-xs font-mono text-rose-200"
        >
          <strong className="mr-2">
            {run.error_code ?? "RUN_ERROR"}:
          </strong>
          <span>{run.error_message}</span>
        </div>
      )}

      {run ? (
        <>
          <StateStepper
            currentState={run.status}
            transitions={run.transitions}
          />

          <ParityGauge
            globalScore={
              report?.summary.parity_score ?? run.current_parity_score
            }
            bestScore={run.best_parity_score}
            minThreshold={minThreshold}
            blockingMismatches={report?.summary.blocking_mismatches ?? 0}
            currentIteration={report?.iteration ?? run.current_iteration}
            healingUsed={run.healing_attempts_count}
            maxHealing={run.max_healing_attempts}
            dimensions={report?.dimensions ?? null}
          />

          {report?.load_metrics?.enabled && (
            <section
              aria-label="Concurrent Latency Profile"
              className="rounded-xl border border-slate-800 bg-slate-900/75 p-4 flex flex-wrap items-center justify-between gap-4 text-xs"
            >
              <div className="flex items-center gap-3">
                <span className="font-semibold uppercase tracking-wider text-slate-400">
                  Load Profile
                </span>
                <span
                  className={`px-2 py-0.5 rounded font-mono font-semibold ${
                    report.load_metrics.passed
                      ? "bg-emerald-950/50 text-emerald-300 border border-emerald-500/35"
                      : "bg-rose-950/50 text-rose-300 border border-rose-500/35"
                  }`}
                >
                  {report.load_metrics.passed ? "PASSED" : "REGRESSION"}
                </span>
              </div>
              <div className="flex flex-wrap items-center gap-5 font-mono tabular-nums text-slate-300">
                <span>
                  p95 Legacy: <strong>{report.load_metrics.legacy_p95_ms.toFixed(1)}ms</strong>
                </span>
                <span>
                  p95 Target: <strong>{report.load_metrics.target_p95_ms.toFixed(1)}ms</strong>
                </span>
                <span>
                  Error Rate: {report.load_metrics.target_error_rate_pct.toFixed(2)}%
                </span>
              </div>
            </section>
          )}

          {report && (
            <section className="rounded-xl border border-slate-800 bg-slate-900/75 overflow-hidden">
              <div className="px-5 py-3 flex flex-wrap items-center justify-between gap-3">
                <div className="flex flex-wrap items-center gap-3 text-xs">
                  <h2 className="font-semibold uppercase tracking-wider text-slate-400">
                    Infrastructure &amp; Container Logs (Iter #{report.iteration})
                  </h2>
                  <span
                    className={`px-2 py-0.5 rounded font-mono border ${
                      report.infra_diagnostics.tflocal_applied
                        ? "border-emerald-500/35 bg-emerald-950/40 text-emerald-200"
                        : "border-slate-700 bg-slate-950 text-slate-400"
                    }`}
                  >
                    Terraform:{" "}
                    {report.infra_diagnostics.tflocal_applied
                      ? `Applied (${report.infra_diagnostics.tflocal_resources_count} AWS resources)`
                      : "Disabled"}
                  </span>
                </div>
                <button
                  type="button"
                  aria-expanded={showInfraLogs}
                  onClick={() => setShowInfraLogs((v) => !v)}
                  className="inline-flex items-center gap-1 text-xs text-sky-300 hover:text-sky-200"
                >
                  <span>{showInfraLogs ? "Hide Container Tails" : "Inspect Container Tails"}</span>
                  {showInfraLogs ? (
                    <ChevronUp className="w-3.5 h-3.5" aria-hidden="true" />
                  ) : (
                    <ChevronDown className="w-3.5 h-3.5" aria-hidden="true" />
                  )}
                </button>
              </div>

              {showInfraLogs && (
                <div className="border-t border-slate-800 grid grid-cols-1 lg:grid-cols-2 divide-y lg:divide-y-0 lg:divide-x divide-slate-800 bg-slate-950">
                  <div className="p-4">
                    <h3 className="text-xs font-mono font-semibold text-slate-300 mb-2">
                      legacy-app logs tail ({report.infra_diagnostics.legacy_logs_tail.length})
                    </h3>
                    <pre className="text-[11px] font-mono text-slate-300 leading-5 overflow-x-auto max-h-56">
                      {report.infra_diagnostics.legacy_logs_tail.length > 0
                        ? report.infra_diagnostics.legacy_logs_tail.join("\n")
                        : "No log lines captured."}
                    </pre>
                  </div>
                  <div className="p-4">
                    <h3 className="text-xs font-mono font-semibold text-slate-300 mb-2">
                      target-app logs tail ({report.infra_diagnostics.target_logs_tail.length})
                    </h3>
                    <pre className="text-[11px] font-mono text-slate-300 leading-5 overflow-x-auto max-h-56">
                      {report.infra_diagnostics.target_logs_tail.length > 0
                        ? report.infra_diagnostics.target_logs_tail.join("\n")
                        : "No log lines captured."}
                    </pre>
                  </div>
                </div>
              )}
            </section>
          )}

          <section className="rounded-xl border border-slate-800 bg-slate-900/75 overflow-hidden">
            <div className="px-5 py-4 border-b border-slate-800 flex flex-wrap items-center justify-between gap-3">
              <div className="flex flex-wrap items-center gap-3">
                <h2 className="text-sm font-semibold text-slate-100">
                  Differential Test Cases
                </h2>
                {run.iterations.length > 0 && (
                  <div className="flex items-center gap-1.5">
                    {run.iterations.map((it) => (
                      <button
                        key={it.iteration_number}
                        type="button"
                        onClick={() =>
                          void handleSelectIteration(it.iteration_number)
                        }
                        className={`px-2.5 py-1 rounded-md text-xs font-mono border transition-colors ${
                          selectedIter === it.iteration_number
                            ? "border-sky-500 bg-sky-950/70 text-sky-200 font-semibold"
                            : "border-slate-700 bg-slate-950 text-slate-400 hover:text-slate-200"
                        }`}
                      >
                        Iter #{it.iteration_number} ({it.parity_score.toFixed(1)}%)
                      </button>
                    ))}
                  </div>
                )}
              </div>

              <label className="inline-flex items-center gap-2 text-xs text-slate-300 cursor-pointer select-none">
                <input
                  type="checkbox"
                  checked={onlyFailed}
                  onChange={(e) => setOnlyFailed(e.target.checked)}
                  className="rounded border-slate-600 bg-slate-950 text-sky-500"
                />
                <span>Only Failures</span>
              </label>
            </div>

            {!report ? (
              <div className="p-8 text-center text-xs text-slate-400">
                {isTerminal
                  ? "No parity report generated for this run."
                  : "Waiting for mc-validator to finish the current validation pass…"}
              </div>
            ) : displayedCases.length === 0 ? (
              <div className="p-8 text-center text-xs text-emerald-300">
                No failing test cases in Iteration #{report.iteration}.
              </div>
            ) : (
              <div
                tabIndex={0}
                role="region"
                aria-labelledby="cases-table-caption"
                className="table-wrapper"
              >
                <table className="w-full text-left text-xs border-collapse">
                  <caption id="cases-table-caption" className="sr-only">
                    Differential test cases for iteration {report.iteration}
                  </caption>
                  <thead className="bg-slate-950 text-slate-400 border-b border-slate-800">
                    <tr>
                      <th scope="col" className="px-5 py-3 font-semibold">
                        ID
                      </th>
                      <th scope="col" className="px-4 py-3 font-semibold">
                        Test Case
                      </th>
                      <th scope="col" className="px-4 py-3 font-semibold">
                        HTTP
                      </th>
                      <th scope="col" className="px-4 py-3 font-semibold">
                        Side-Effects
                      </th>
                      <th scope="col" className="px-4 py-3 font-semibold">
                        Score
                      </th>
                      <th scope="col" className="px-5 py-3 font-semibold text-right">
                        Diff Inspector
                      </th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-slate-800/80">
                    {displayedCases.map((tc) => {
                      const sfx = summarizeSideEffects(tc);
                      return (
                        <tr
                          key={tc.case_id}
                          className={
                            tc.passed
                              ? "hover:bg-slate-800/35"
                              : "bg-rose-950/15 hover:bg-rose-950/25"
                          }
                        >
                          <th
                            scope="row"
                            className="px-5 py-3 font-mono text-slate-100 whitespace-nowrap"
                          >
                            <span>{tc.case_id}</span>
                            {tc.blocking && (
                              <span className="ml-2 px-1.5 py-0.5 rounded text-[10px] border border-amber-500/40 bg-amber-950/50 text-amber-200">
                                BLOCKING
                              </span>
                            )}
                          </th>
                          <td className="px-4 py-3 text-slate-200">
                            {tc.case_name}
                          </td>
                          <td className="px-4 py-3 font-mono tabular-nums whitespace-nowrap">
                            <span
                              className={`px-2 py-0.5 rounded border ${
                                tc.http.matched
                                  ? "border-emerald-500/35 bg-emerald-950/40 text-emerald-200"
                                  : "border-rose-500/40 bg-rose-950/50 text-rose-200"
                              }`}
                            >
                              {tc.http.matched ? "MATCH" : "MISMATCH"} (
                              {tc.http.legacy_status}/{tc.http.target_status})
                            </span>
                          </td>
                          <td className="px-4 py-3 font-mono whitespace-nowrap">
                            <span
                              className={`px-2 py-0.5 rounded border ${
                                sfx.ok
                                  ? "border-emerald-500/35 bg-emerald-950/40 text-emerald-200"
                                  : "border-amber-500/40 bg-amber-950/50 text-amber-200"
                              }`}
                            >
                              {sfx.label}
                            </span>
                          </td>
                          <td className="px-4 py-3 font-mono font-semibold tabular-nums">
                            <span
                              className={
                                tc.passed ? "text-emerald-300" : "text-rose-300"
                              }
                            >
                              {formatScore(tc.case_score)}
                            </span>
                          </td>
                          <td className="px-5 py-3 text-right whitespace-nowrap">
                            <Link
                              href={`/runs/${encodeURIComponent(runId)}/cases/${encodeURIComponent(tc.case_id)}?iteration=${report.iteration}`}
                              className="px-2.5 py-1 rounded-md border border-slate-700 bg-slate-900 hover:bg-slate-800 text-sky-300 font-medium transition-colors"
                            >
                              View Diff
                            </Link>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </section>

          {report && (
            <section className="rounded-xl border border-slate-800 bg-slate-900/75 overflow-hidden">
              <div className="px-5 py-3 flex flex-wrap items-center justify-between gap-3">
                <div className="flex flex-wrap items-center gap-3 text-xs">
                  <h2 className="font-semibold uppercase tracking-wider text-slate-400">
                    Infrastructure &amp; Container Logs (Iter #{report.iteration})
                  </h2>
                  <span
                    className={`px-2 py-0.5 rounded font-mono border ${
                      report.infra_diagnostics.tflocal_applied
                        ? "border-emerald-500/35 bg-emerald-950/40 text-emerald-200"
                        : "border-slate-700 bg-slate-950 text-slate-400"
                    }`}
                  >
                    Terraform:{" "}
                    {report.infra_diagnostics.tflocal_applied
                      ? `Applied (${report.infra_diagnostics.tflocal_resources_count} AWS resources)`
                      : "Disabled"}
                  </span>
                </div>
                <button
                  type="button"
                  aria-expanded={showInfraLogs}
                  onClick={() => setShowInfraLogs((v) => !v)}
                  className="inline-flex items-center gap-1 text-xs text-sky-300 hover:text-sky-200"
                >
                  <span>{showInfraLogs ? "Hide Container Tails" : "Inspect Container Tails"}</span>
                  {showInfraLogs ? (
                    <ChevronUp className="w-3.5 h-3.5" aria-hidden="true" />
                  ) : (
                    <ChevronDown className="w-3.5 h-3.5" aria-hidden="true" />
                  )}
                </button>
              </div>

              {showInfraLogs && (
                <div className="border-t border-slate-800 grid grid-cols-1 lg:grid-cols-2 divide-y lg:divide-y-0 lg:divide-x divide-slate-800 bg-slate-950">
                  <div className="p-4">
                    <h3 className="text-xs font-mono font-semibold text-slate-300 mb-2">
                      legacy-app logs tail ({report.infra_diagnostics.legacy_logs_tail.length})
                    </h3>
                    <pre className="text-[11px] font-mono text-slate-300 leading-5 overflow-x-auto max-h-56">
                      {report.infra_diagnostics.legacy_logs_tail.length > 0
                        ? report.infra_diagnostics.legacy_logs_tail.join("\n")
                        : "No log lines captured."}
                    </pre>
                  </div>
                  <div className="p-4">
                    <h3 className="text-xs font-mono font-semibold text-slate-300 mb-2">
                      target-app logs tail ({report.infra_diagnostics.target_logs_tail.length})
                    </h3>
                    <pre className="text-[11px] font-mono text-slate-300 leading-5 overflow-x-auto max-h-56">
                      {report.infra_diagnostics.target_logs_tail.length > 0
                        ? report.infra_diagnostics.target_logs_tail.join("\n")
                        : "No log lines captured."}
                    </pre>
                  </div>
                </div>
              )}
            </section>
          )}

          <section className="rounded-xl border border-slate-800 bg-slate-900/75 overflow-hidden">
            <div className="px-5 py-3 border-b border-slate-800 flex flex-wrap items-center justify-between gap-3">
              <div className="flex items-center gap-3">
                <h2 className="text-xs font-semibold uppercase tracking-wider text-slate-400">
                  Live Stream (SSE /events · {displayedEvents.length})
                </h2>
                <button
                  type="button"
                  aria-expanded={showTransitions}
                  onClick={() => setShowTransitions((v) => !v)}
                  className="inline-flex items-center gap-1 text-xs text-slate-400 hover:text-slate-200"
                >
                  <span>State Transitions ({run.transitions.length})</span>
                  {showTransitions ? (
                    <ChevronUp className="w-3.5 h-3.5" aria-hidden="true" />
                  ) : (
                    <ChevronDown className="w-3.5 h-3.5" aria-hidden="true" />
                  )}
                </button>
              </div>

              <div className="flex flex-wrap items-center gap-2 text-xs">
                {(
                  ["all", "state", "validator", "healing", "logs"] as const
                ).map((cat) => (
                  <button
                    key={cat}
                    type="button"
                    onClick={() => setLogFilter(cat)}
                    className={`px-2 py-1 rounded font-mono border capitalize transition-colors ${
                      logFilter === cat
                        ? "border-sky-500 bg-sky-950/70 text-sky-200"
                        : "border-slate-700 bg-slate-950 text-slate-400 hover:text-slate-200"
                    }`}
                  >
                    {cat}
                  </button>
                ))}
                <label className="ml-2 inline-flex items-center gap-1.5 text-slate-400 cursor-pointer">
                  <input
                    type="checkbox"
                    checked={autoScrollLogs}
                    onChange={(e) => setAutoScrollLogs(e.target.checked)}
                    className="rounded border-slate-600 bg-slate-950 text-sky-500"
                  />
                  <span>Follow</span>
                </label>
              </div>
            </div>

            {showTransitions && (
              <div className="border-b border-slate-800 bg-slate-950/80 px-5 py-3 text-xs font-mono space-y-1 max-h-48 overflow-y-auto">
                {run.transitions.map((tr, i) => (
                  <div key={i} className="text-slate-300 flex gap-3">
                    <span className="text-slate-500 shrink-0">
                      {formatTimestamp(tr.created_at)}
                    </span>
                    <span className="text-sky-300">
                      {tr.from_state} &rarr; {tr.to_state}
                    </span>
                    <span className="text-slate-400">({tr.reason})</span>
                  </div>
                ))}
              </div>
            )}

            <div
              ref={logBoxRef}
              className="bg-slate-950 p-4 h-72 overflow-y-auto font-mono text-xs leading-6 space-y-1"
            >
              {displayedEvents.length === 0 ? (
                <p className="text-slate-500">
                  No SSE events received for this filter yet.
                </p>
              ) : (
                displayedEvents.map((ev) => (
                  <div
                    key={ev.seq}
                    className="flex items-start gap-2.5 text-slate-300"
                  >
                    <span className="text-slate-600 shrink-0 tabular-nums">
                      #{ev.seq}
                    </span>
                    <span className="text-slate-500 shrink-0 tabular-nums">
                      {formatTimestamp(ev.ts)}
                    </span>
                    <span className="text-sky-400 shrink-0">[{ev.type}]</span>
                    <span className="break-all text-slate-200">
                      {formatSSEMessage(ev)}
                    </span>
                  </div>
                ))
              )}
            </div>

            <div className="px-5 py-2.5 border-t border-slate-800 bg-slate-900/50 flex flex-wrap items-center justify-between gap-3 text-[11px] font-mono text-slate-400">
              <span>
                Run {shortId(run.id)} · Base SHA {shortSha(run.target_base_sha)} ·
                Best SHA {shortSha(run.target_best_sha)}
              </span>
              {report && (
                <span>
                  Iter #{report.iteration} duration:{" "}
                  {formatDurationMs(report.summary.duration_ms)}
                </span>
              )}
            </div>
          </section>
        </>
      ) : (
        <div className="rounded-xl border border-slate-800 bg-slate-900/75 p-10 text-center text-sm text-slate-400">
          {loading ? "Loading run breakdown…" : "Run not found."}
        </div>
      )}
    </div>
  );
}
