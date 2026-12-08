"use client";

import Link from "next/link";
import { useParams, useSearchParams } from "next/navigation";
import { Suspense, useEffect, useRef, useState } from "react";
import { AlertCircle, ArrowLeft, CheckCircle2, XCircle } from "lucide-react";
import { SideBySideJsonDiff } from "@/components/SideBySideJsonDiff";
import { getIterationReport, getRun, getRunPlan } from "@/lib/api";
import { formatScore } from "@/lib/format";
import type { CaseParityResult, TestCase } from "@/lib/types";

type DiffTabId = "http" | "postgres" | "sqs" | "s3" | "dynamodb";

function DiffInspectorContent() {
  const params = useParams<{ runId: string; caseId: string }>();
  const searchParams = useSearchParams();

  const runId = params.runId;
  const caseId = decodeURIComponent(params.caseId);
  const iterationQuery = searchParams.get("iteration");

  const [iterationNum, setIterationNum] = useState<number>(0);
  const [caseResult, setCaseResult] = useState<CaseParityResult | null>(null);
  const [planCase, setPlanCase] = useState<TestCase | null>(null);
  const [activeTab, setActiveTab] = useState<DiffTabId>("http");
  const [loading, setLoading] = useState(true);
  const [errorBanner, setErrorBanner] = useState<string | null>(null);

  const tabRefs = useRef<Record<DiffTabId, HTMLButtonElement | null>>({
    http: null,
    postgres: null,
    sqs: null,
    s3: null,
    dynamodb: null,
  });

  useEffect(() => {
    let active = true;
    const load = async () => {
      try {
        let targetIter = iterationQuery ? Number(iterationQuery) : 0;
        if (!Number.isInteger(targetIter) || targetIter < 1) {
          const detail = await getRun(runId);
          targetIter =
            detail.iterations.length > 0
              ? detail.iterations[detail.iterations.length - 1]!.iteration_number
              : 1;
        }

        const [report, plan] = await Promise.all([
          getIterationReport(runId, targetIter, { caseId }),
          getRunPlan(runId).catch(() => null),
        ]);

        if (!active) return;

        setIterationNum(targetIter);
        const foundCase =
          report.cases.find((c) => c.case_id === caseId) ?? null;
        if (!foundCase) {
          setErrorBanner(
            `Test case ${caseId} was not found in iteration #${targetIter}.`,
          );
        }
        setCaseResult(foundCase);
        setPlanCase(plan?.cases.find((c) => c.id === caseId) ?? null);
      } catch (err) {
        if (active) {
          setErrorBanner(
            err instanceof Error
              ? err.message
              : "Failed to load diff inspector data",
          );
        }
      } finally {
        if (active) setLoading(false);
      }
    };
    void load();
    return () => {
      active = false;
    };
  }, [runId, caseId, iterationQuery]);

  const tabOrder: DiffTabId[] = [
    "http",
    "postgres",
    "sqs",
    "s3",
    "dynamodb",
  ];

  const handleTabKeyDown = (e: React.KeyboardEvent, idx: number) => {
    let nextIdx: number | null = null;
    if (e.key === "ArrowRight") {
      nextIdx = (idx + 1) % tabOrder.length;
    } else if (e.key === "ArrowLeft") {
      nextIdx = (idx - 1 + tabOrder.length) % tabOrder.length;
    } else if (e.key === "Home") {
      nextIdx = 0;
    } else if (e.key === "End") {
      nextIdx = tabOrder.length - 1;
    }
    if (nextIdx !== null) {
      e.preventDefault();
      const nextId = tabOrder[nextIdx]!;
      setActiveTab(nextId);
      tabRefs.current[nextId]?.focus();
    }
  };

  const tabDefinitions: Array<{
    id: DiffTabId;
    label: string;
    matched: boolean;
    count: number;
  }> = caseResult
    ? [
        {
          id: "http",
          label: "HTTP Payload & Headers",
          matched: caseResult.http.matched,
          count:
            caseResult.http.json_diffs.length +
            caseResult.http.header_diffs.length,
        },
        {
          id: "postgres",
          label: "PostgreSQL",
          matched: caseResult.side_effects.postgres.matched,
          count: caseResult.side_effects.postgres.table_diffs.length,
        },
        {
          id: "sqs",
          label: "SQS / DLQ",
          matched: caseResult.side_effects.sqs.matched,
          count: caseResult.side_effects.sqs.queue_diffs.length,
        },
        {
          id: "s3",
          label: "S3",
          matched: caseResult.side_effects.s3.matched,
          count: caseResult.side_effects.s3.bucket_diffs.length,
        },
        {
          id: "dynamodb",
          label: "DynamoDB",
          matched: caseResult.side_effects.dynamodb.matched,
          count: caseResult.side_effects.dynamodb.table_diffs.length,
        },
      ]
    : [];

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div className="space-y-1">
          <div className="flex items-center gap-3 text-xs text-slate-400">
            <Link
              href={`/runs/${encodeURIComponent(runId)}`}
              className="inline-flex items-center gap-1 hover:text-slate-100 transition-colors"
            >
              <ArrowLeft className="w-3.5 h-3.5" aria-hidden="true" />
              <span>Breakdown</span>
            </Link>
            <span>/</span>
            <span className="font-mono text-slate-300">
              Iteration #{iterationNum || "—"}
            </span>
          </div>

          <div className="flex flex-wrap items-center gap-3">
            <h1 className="text-xl sm:text-2xl font-bold tracking-tight text-slate-100">
              {caseId}: {caseResult?.case_name ?? "Diff Inspector"}
            </h1>
            {caseResult?.blocking && (
              <span className="px-2 py-0.5 rounded border border-amber-500/40 bg-amber-950/60 text-amber-200 text-xs font-mono">
                BLOCKING
              </span>
            )}
            {caseResult && (
              <span
                className={`inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-full border text-xs font-mono font-semibold tabular-nums ${
                  caseResult.passed
                    ? "border-emerald-500/40 bg-emerald-950/50 text-emerald-200"
                    : "border-rose-500/45 bg-rose-950/60 text-rose-200"
                }`}
              >
                {caseResult.passed ? (
                  <CheckCircle2 className="w-3.5 h-3.5" aria-hidden="true" />
                ) : (
                  <XCircle className="w-3.5 h-3.5" aria-hidden="true" />
                )}
                <span>Score: {formatScore(caseResult.case_score)}</span>
              </span>
            )}
          </div>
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

      {planCase && (
        <section
          aria-label="Dispatched Request Contract"
          className="rounded-xl border border-slate-800 bg-slate-900/75 p-4 text-xs"
        >
          <div className="flex flex-wrap items-center gap-3 font-mono">
            <span className="px-2 py-0.5 rounded bg-sky-950/60 border border-sky-500/35 text-sky-200 font-semibold">
              {planCase.request.method}
            </span>
            <span className="text-slate-100">{planCase.request.path}</span>
          </div>
          {planCase.request.body !== undefined &&
            planCase.request.body !== null && (
              <pre className="mt-3 rounded-lg border border-slate-800 bg-slate-950 p-3 font-mono text-slate-300 overflow-x-auto max-h-40">
                {JSON.stringify(planCase.request.body, null, 2)}
              </pre>
            )}
        </section>
      )}

      {caseResult ? (
        <div className="space-y-4">
          <div
            role="tablist"
            aria-label="Differential parity dimensions"
            className="flex overflow-x-auto border-b border-slate-800 gap-2"
          >
            {tabDefinitions.map((tab, idx) => {
              const selected = activeTab === tab.id;
              return (
                <button
                  key={tab.id}
                  ref={(el) => {
                    tabRefs.current[tab.id] = el;
                  }}
                  id={`tab-${tab.id}`}
                  type="button"
                  role="tab"
                  aria-selected={selected}
                  tabIndex={selected ? 0 : -1}
                  onClick={() => setActiveTab(tab.id)}
                  onKeyDown={(e) => handleTabKeyDown(e, idx)}
                  className={`flex-none inline-flex items-center gap-2 px-4 py-2.5 text-xs font-medium whitespace-nowrap transition-colors ${
                    selected
                      ? "text-sky-300"
                      : "text-slate-400 hover:text-slate-200"
                  }`}
                >
                  <span>{tab.label}</span>
                  <span
                    className={`px-1.5 py-0.5 rounded font-mono text-[10px] ${
                      tab.matched
                        ? "bg-emerald-950/60 text-emerald-300 border border-emerald-500/30"
                        : "bg-rose-950/60 text-rose-300 border border-rose-500/35"
                    }`}
                  >
                    {tab.matched ? "OK" : `${tab.count || "!"} DIFF`}
                  </span>
                </button>
              );
            })}
          </div>

          <div
            role="tabpanel"
            aria-labelledby="tab-http"
            hidden={activeTab !== "http"}
            tabIndex={activeTab === "http" ? 0 : undefined}
          >
            <div className="space-y-4">
              <SideBySideJsonDiff
                legacyBody={caseResult.http.legacy_body}
                targetBody={caseResult.http.target_body}
                legacyStatus={caseResult.http.legacy_status}
                targetStatus={caseResult.http.target_status}
                legacyLatencyMs={caseResult.http.legacy_latency_ms}
                targetLatencyMs={caseResult.http.target_latency_ms}
                jsonDiffs={caseResult.http.json_diffs}
                normalizedFields={caseResult.http.normalized_fields}
              />

              {caseResult.http.header_diffs.length > 0 && (
                <div className="rounded-xl border border-slate-800 bg-slate-900/75 overflow-hidden">
                  <div className="px-4 py-2.5 border-b border-slate-800">
                    <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-400">
                      Whitelisted Header Mismatches
                    </h3>
                  </div>
                  <div className="table-wrapper">
                    <table className="w-full text-left text-xs">
                      <thead className="bg-slate-950 text-slate-400 border-b border-slate-800">
                        <tr>
                          <th scope="col" className="px-4 py-2.5 font-semibold">
                            Header
                          </th>
                          <th scope="col" className="px-4 py-2.5 font-semibold">
                            Legacy Value
                          </th>
                          <th scope="col" className="px-4 py-2.5 font-semibold">
                            Target Value
                          </th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-slate-800/80 font-mono">
                        {caseResult.http.header_diffs.map((hd, idx) => (
                          <tr key={idx}>
                            <td className="px-4 py-2.5 text-slate-100">
                              {hd.header}
                            </td>
                            <td className="px-4 py-2.5 text-emerald-200">
                              {hd.legacy_value || "—"}
                            </td>
                            <td className="px-4 py-2.5 text-rose-200">
                              {hd.target_value || "—"}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                </div>
              )}
            </div>
          </div>

          <div
            role="tabpanel"
            aria-labelledby="tab-postgres"
            hidden={activeTab !== "postgres"}
            tabIndex={activeTab === "postgres" ? 0 : undefined}
          >
            <div className="rounded-xl border border-slate-800 bg-slate-900/75 p-4 space-y-3">
              {caseResult.side_effects.postgres.table_diffs.length === 0 ? (
                <p className="text-xs text-slate-400">
                  No PostgreSQL table probes recorded for this case.
                </p>
              ) : (
                caseResult.side_effects.postgres.table_diffs.map((td) => (
                  <div
                    key={td.table}
                    className="rounded-lg border border-slate-800 bg-slate-950 p-4 text-xs space-y-2"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2 font-mono">
                      <span className="font-semibold text-slate-100">
                        Table: {td.table}
                      </span>
                      <span className="tabular-nums text-slate-300">
                        Legacy delta: <strong>{td.legacy_delta_rows}</strong>{" "}
                        rows · Target delta:{" "}
                        <strong>{td.target_delta_rows}</strong> rows
                      </span>
                    </div>
                    {td.row_mismatches.length > 0 && (
                      <pre className="rounded border border-rose-500/35 bg-rose-950/20 p-3 font-mono text-rose-100 overflow-x-auto">
                        {JSON.stringify(td.row_mismatches, null, 2)}
                      </pre>
                    )}
                  </div>
                ))
              )}
            </div>
          </div>

          <div
            role="tabpanel"
            aria-labelledby="tab-sqs"
            hidden={activeTab !== "sqs"}
            tabIndex={activeTab === "sqs" ? 0 : undefined}
          >
            <div className="rounded-xl border border-slate-800 bg-slate-900/75 p-4 space-y-3">
              {caseResult.side_effects.sqs.queue_diffs.length === 0 ? (
                <p className="text-xs text-slate-400">
                  No SQS/DLQ probes recorded for this case.
                </p>
              ) : (
                caseResult.side_effects.sqs.queue_diffs.map((qd) => (
                  <div
                    key={qd.queue}
                    className={`rounded-lg border p-4 text-xs space-y-2 ${
                      qd.target_dlq_count > 0 ||
                      qd.legacy_messages_count !== qd.target_messages_count
                        ? "border-rose-500/40 bg-rose-950/20"
                        : "border-slate-800 bg-slate-950"
                    }`}
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2 font-mono">
                      <span className="font-semibold text-slate-100">
                        Queue: {qd.queue}
                      </span>
                      <span className="tabular-nums text-slate-300">
                        Legacy={qd.legacy_messages_count} msgs · Target=
                        {qd.target_messages_count} msgs · DLQ=
                        {qd.target_dlq_count}
                        {qd.dlq_name ? ` (${qd.dlq_name})` : ""}
                      </span>
                    </div>
                    {qd.reason && (
                      <p className="font-mono text-amber-300">
                        Reason: {qd.reason}
                      </p>
                    )}
                  </div>
                ))
              )}
            </div>
          </div>

          <div
            role="tabpanel"
            aria-labelledby="tab-s3"
            hidden={activeTab !== "s3"}
            tabIndex={activeTab === "s3" ? 0 : undefined}
          >
            <div className="rounded-xl border border-slate-800 bg-slate-900/75 p-4 space-y-3">
              {caseResult.side_effects.s3.bucket_diffs.length === 0 ? (
                <p className="text-xs text-slate-400">
                  No S3 bucket probes recorded for this case.
                </p>
              ) : (
                caseResult.side_effects.s3.bucket_diffs.map((bd) => (
                  <div
                    key={bd.bucket}
                    className="rounded-lg border border-slate-800 bg-slate-950 p-4 text-xs font-mono flex flex-wrap items-center justify-between gap-3"
                  >
                    <span className="font-semibold text-slate-100">
                      Bucket: {bd.bucket}
                    </span>
                    <div className="flex flex-wrap items-center gap-4 tabular-nums text-slate-300">
                      <span>
                        Objects: {bd.legacy_objects} vs {bd.target_objects}
                      </span>
                      <span>
                        Content-Type:{" "}
                        {bd.content_type_matched ? "OK" : "MISMATCH"}
                      </span>
                      <span>Size Delta: {bd.size_bytes_delta}B</span>
                      <span>
                        SHA-256: {bd.sha256_matched ? "MATCH" : "MISMATCH"}
                      </span>
                    </div>
                  </div>
                ))
              )}
            </div>
          </div>

          <div
            role="tabpanel"
            aria-labelledby="tab-dynamodb"
            hidden={activeTab !== "dynamodb"}
            tabIndex={activeTab === "dynamodb" ? 0 : undefined}
          >
            <div className="rounded-xl border border-slate-800 bg-slate-900/75 p-4 space-y-3">
              {caseResult.side_effects.dynamodb.table_diffs.length === 0 ? (
                <p className="text-xs text-slate-400">
                  No DynamoDB table probes recorded for this case.
                </p>
              ) : (
                caseResult.side_effects.dynamodb.table_diffs.map((dd) => (
                  <div
                    key={dd.table}
                    className="rounded-lg border border-slate-800 bg-slate-950 p-4 text-xs space-y-2"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2 font-mono">
                      <span className="font-semibold text-slate-100">
                        DynamoDB Table: {dd.table}
                      </span>
                      <span className="tabular-nums text-slate-300">
                        Legacy delta: {dd.legacy_items_delta} · Target delta:{" "}
                        {dd.target_items_delta}
                      </span>
                    </div>
                    {dd.item_mismatches.length > 0 && (
                      <pre className="rounded border border-rose-500/35 bg-rose-950/20 p-3 font-mono text-rose-100 overflow-x-auto">
                        {JSON.stringify(dd.item_mismatches, null, 2)}
                      </pre>
                    )}
                  </div>
                ))
              )}
            </div>
          </div>
        </div>
      ) : (
        <div className="rounded-xl border border-slate-800 bg-slate-900/75 p-10 text-center text-sm text-slate-400">
          {loading
            ? "Loading differential comparison…"
            : "Case parity details unavailable."}
        </div>
      )}
    </div>
  );
}

export default function DiffInspectorPage() {
  return (
    <Suspense
      fallback={
        <div className="rounded-xl border border-slate-800 bg-slate-900/75 p-10 text-center text-sm text-slate-400">
          Loading diff inspector…
        </div>
      }
    >
      <DiffInspectorContent />
    </Suspense>
  );
}
