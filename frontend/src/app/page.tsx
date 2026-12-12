"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { useCallback, useEffect, useState } from "react";
import {
  AlertCircle,
  CheckCircle2,
  ChevronLeft,
  ChevronRight,
  FileCode2,
  Play,
  RefreshCw,
  Terminal,
  XCircle,
} from "lucide-react";
import { ModalDialog } from "@/components/ModalDialog";
import { StatusBadge } from "@/components/StatusBadge";
import {
  ApiError,
  createRun,
  getConfig,
  getPreflight,
  listRuns,
  updateConfig,
} from "@/lib/api";
import { formatDateTime, formatDurationMs, formatScore, shortId } from "@/lib/format";
import {
  ALL_RUN_STATES,
  TERMINAL_STATES,
  type ConfigResponse,
  type PreflightReport,
  type RunListItem,
  type RunState,
} from "@/lib/types";

const PAGE_LIMIT = 15;

export default function DashboardPage() {
  const router = useRouter();

  const [preflight, setPreflight] = useState<PreflightReport | null>(null);
  const [config, setConfig] = useState<ConfigResponse | null>(null);
  const [runs, setRuns] = useState<RunListItem[]>([]);
  const [totalRuns, setTotalRuns] = useState(0);
  const [statusFilter, setStatusFilter] = useState<RunState | "">("");
  const [offset, setOffset] = useState(0);

  const [loading, setLoading] = useState(true);
  const [preflightLoading, setPreflightLoading] = useState(false);
  const [startingRun, setStartingRun] = useState(false);
  const [errorBanner, setErrorBanner] = useState<string | null>(null);
  const [noticeBanner, setNoticeBanner] = useState<string | null>(null);

  const [configModalOpen, setConfigModalOpen] = useState(false);
  const [draftYAML, setDraftYAML] = useState("");
  const [savingConfig, setSavingConfig] = useState(false);
  const [configModalError, setConfigModalError] = useState<string | null>(null);

  const loadRunsOnly = useCallback(
    async (filterValue: RunState | "", nextOffset: number) => {
      const res = await listRuns({
        status: filterValue,
        limit: PAGE_LIMIT,
        offset: nextOffset,
      });
      setRuns(res.items);
      setTotalRuns(res.total);
    },
    [],
  );

  const loadAll = useCallback(async () => {
    setErrorBanner(null);
    const [pfRes, cfgRes, runsRes] = await Promise.allSettled([
      getPreflight(),
      getConfig(),
      listRuns({ status: statusFilter, limit: PAGE_LIMIT, offset }),
    ]);

    const errors: string[] = [];
    if (pfRes.status === "fulfilled") {
      setPreflight(pfRes.value);
    } else {
      errors.push(
        pfRes.reason instanceof Error
          ? pfRes.reason.message
          : "Failed to run preflight checks",
      );
    }

    if (cfgRes.status === "fulfilled") {
      setConfig(cfgRes.value);
    } else {
      errors.push(
        cfgRes.reason instanceof Error
          ? cfgRes.reason.message
          : "Failed to load config.yaml",
      );
    }

    if (runsRes.status === "fulfilled") {
      setRuns(runsRes.value.items);
      setTotalRuns(runsRes.value.total);
    } else {
      errors.push(
        runsRes.reason instanceof Error
          ? runsRes.reason.message
          : "Failed to load runs",
      );
    }

    if (errors.length > 0) {
      setErrorBanner(errors[0] ?? "Unable to reach mc-server");
    }
    setLoading(false);
  }, [offset, statusFilter]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const activeRun = runs.find((r) => !TERMINAL_STATES.has(r.status)) ?? null;

  useEffect(() => {
    if (!activeRun) {
      return;
    }
    const timer = setInterval(() => {
      void loadRunsOnly(statusFilter, offset).catch(() => undefined);
    }, 5000);
    return () => clearInterval(timer);
  }, [activeRun, loadRunsOnly, offset, statusFilter]);

  const handleRevalidatePreflight = async () => {
    setPreflightLoading(true);
    setErrorBanner(null);
    setNoticeBanner(null);
    try {
      const res = await getPreflight();
      setPreflight(res);
      setNoticeBanner(
        res.ready
          ? "All preflight environment checks passed."
          : "Preflight completed with failing checks. Inspect details below.",
      );
    } catch (err) {
      setErrorBanner(
        err instanceof Error ? err.message : "Preflight check failed",
      );
    } finally {
      setPreflightLoading(false);
    }
  };

  const handleStartRun = async () => {
    setStartingRun(true);
    setErrorBanner(null);
    setNoticeBanner(null);
    try {
      const created = await createRun();
      router.push(`/runs/${encodeURIComponent(created.id)}`);
    } catch (err) {
      if (err instanceof ApiError) {
        setErrorBanner(`${err.problem.error_code}: ${err.problem.detail}`);
      } else {
        setErrorBanner(
          err instanceof Error ? err.message : "Failed to start run",
        );
      }
      setStartingRun(false);
    }
  };

  const handleOpenConfigModal = () => {
    setDraftYAML(config?.raw_yaml ?? "");
    setConfigModalError(null);
    setConfigModalOpen(true);
  };

  const handleSaveConfig = async (e: React.FormEvent) => {
    e.preventDefault();
    setSavingConfig(true);
    setConfigModalError(null);
    try {
      const updated = await updateConfig(draftYAML);
      setConfig(updated);
      setConfigModalOpen(false);
      setNoticeBanner("config.yaml validated and reloaded atomically.");
      const pf = await getPreflight();
      setPreflight(pf);
    } catch (err) {
      if (err instanceof ApiError) {
        setConfigModalError(`${err.problem.error_code}: ${err.problem.detail}`);
      } else {
        setConfigModalError(
          err instanceof Error ? err.message : "Failed to save config.yaml",
        );
      }
    } finally {
      setSavingConfig(false);
    }
  };

  const handleStatusFilterChange = async (next: RunState | "") => {
    setStatusFilter(next);
    setOffset(0);
    setErrorBanner(null);
    try {
      await loadRunsOnly(next, 0);
    } catch (err) {
      setErrorBanner(
        err instanceof Error ? err.message : "Failed to filter runs",
      );
    }
  };

  const handlePage = async (nextOffset: number) => {
    setOffset(nextOffset);
    setErrorBanner(null);
    try {
      await loadRunsOnly(statusFilter, nextOffset);
    } catch (err) {
      setErrorBanner(
        err instanceof Error ? err.message : "Failed to paginate runs",
      );
    }
  };

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-slate-100">
            Migration Runs &amp; Preflight
          </h1>
          <p className="text-sm text-slate-400 mt-1">
            {config?.parsed.project_description ||
              "Differential parity validation and sandboxed BYO-CLI self-healing"}
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <button
            type="button"
            onClick={handleOpenConfigModal}
            disabled={!config}
            className="inline-flex items-center gap-2 px-3.5 py-2 rounded-lg border border-slate-700 bg-slate-900 text-sm font-medium text-slate-200 hover:bg-slate-800 disabled:opacity-50 transition-colors"
          >
            <FileCode2 className="w-4 h-4 text-sky-400" aria-hidden="true" />
            <span>Edit config.yaml</span>
          </button>

          <button
            type="button"
            onClick={() => void handleRevalidatePreflight()}
            disabled={preflightLoading}
            className="inline-flex items-center gap-2 px-3.5 py-2 rounded-lg border border-slate-700 bg-slate-900 text-sm font-medium text-slate-200 hover:bg-slate-800 disabled:opacity-50 transition-colors"
          >
            <RefreshCw
              className={`w-4 h-4 text-slate-300 ${preflightLoading ? "animate-spin" : ""}`}
              aria-hidden="true"
            />
            <span>Revalidate Preflight</span>
          </button>

          <button
            type="button"
            onClick={() => void handleStartRun()}
            disabled={startingRun || activeRun !== null}
            className="inline-flex items-center gap-2 px-4 py-2 rounded-lg bg-sky-600 hover:bg-sky-500 text-sm font-semibold text-white shadow-sm disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
          >
            <Play className="w-4 h-4 fill-current" aria-hidden="true" />
            <span>
              {startingRun
                ? "Starting Run…"
                : activeRun
                  ? "Run Active"
                  : "Run Parity Check"}
            </span>
          </button>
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

      {noticeBanner && (
        <div
          aria-live="polite"
          className="rounded-xl border border-emerald-500/35 bg-emerald-950/35 px-4 py-3 text-sm text-emerald-100 flex items-center gap-2.5"
        >
          <CheckCircle2 className="w-4 h-4 text-emerald-300 shrink-0" aria-hidden="true" />
          <span>{noticeBanner}</span>
        </div>
      )}

      {activeRun && (
        <div className="rounded-xl border border-sky-500/40 bg-sky-950/35 px-4 py-3 flex flex-wrap items-center justify-between gap-3 text-sm">
          <div className="flex items-center gap-3">
            <StatusBadge status={activeRun.status} />
            <span className="text-slate-200">
              Active run{" "}
              <code className="font-mono text-sky-300">
                {shortId(activeRun.id)}
              </code>{" "}
              is currently executing (Iteration #{activeRun.current_iteration}).
            </span>
          </div>
          <Link
            href={`/runs/${encodeURIComponent(activeRun.id)}`}
            className="text-xs font-semibold text-sky-300 hover:text-sky-200 underline underline-offset-4"
          >
            Open Live Breakdown &rarr;
          </Link>
        </div>
      )}

      <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
        <section
          aria-label="Local Project Configuration Summary"
          className="lg:col-span-5 rounded-xl border border-slate-800 bg-slate-900/75 p-5 space-y-4"
        >
          <div className="flex items-center justify-between gap-2">
            <h2 className="text-xs font-semibold uppercase tracking-wider text-slate-400">
              Local Environment &amp; Repositories
            </h2>
            {config && (
              <span className="text-xs font-mono text-sky-300 bg-sky-950/60 border border-sky-500/30 px-2 py-0.5 rounded">
                {config.parsed.project_name}
              </span>
            )}
          </div>

          {config ? (
            <dl className="space-y-3 text-xs">
              <div className="rounded-lg border border-slate-800 bg-slate-950/70 p-3">
                <dt className="text-slate-400 font-medium">
                  Legacy Source (Read-Only)
                </dt>
                <dd className="mt-1 flex items-center justify-between gap-2">
                  <code className="font-mono text-slate-100 truncate">
                    {config.parsed.legacy_repo_path}
                  </code>
                  <span className="font-mono text-slate-400 shrink-0">
                    {config.parsed.legacy_language}/{config.parsed.legacy_framework}
                  </span>
                </dd>
              </div>

              <div className="rounded-lg border border-slate-800 bg-slate-950/70 p-3">
                <dt className="text-slate-400 font-medium">
                  Target Repository (Git Worktree Sandboxed)
                </dt>
                <dd className="mt-1 flex items-center justify-between gap-2">
                  <code className="font-mono text-slate-100 truncate">
                    {config.parsed.target_repo_path}
                  </code>
                  <span className="font-mono text-slate-400 shrink-0">
                    {config.parsed.target_language}/{config.parsed.target_framework}
                  </span>
                </dd>
              </div>

              <div className="grid grid-cols-3 gap-2.5 pt-1">
                <div className="rounded-lg border border-slate-800 bg-slate-950/70 p-2.5">
                  <dt className="text-slate-400">BYO-CLI</dt>
                  <dd className="font-mono font-medium text-slate-100 mt-1 truncate">
                    {config.parsed.ai_provider} ({config.parsed.ai_model})
                  </dd>
                </div>
                <div className="rounded-lg border border-slate-800 bg-slate-950/70 p-2.5">
                  <dt className="text-slate-400">Min Parity</dt>
                  <dd className="font-mono font-semibold text-emerald-300 tabular-nums mt-1">
                    {config.parsed.min_parity_score.toFixed(1)}%
                  </dd>
                </div>
                <div className="rounded-lg border border-slate-800 bg-slate-950/70 p-2.5">
                  <dt className="text-slate-400">Max Healings</dt>
                  <dd className="font-mono font-semibold text-slate-100 tabular-nums mt-1">
                    {config.parsed.max_healing_attempts}
                  </dd>
                </div>
              </div>
            </dl>
          ) : (
            <p className="text-xs text-slate-400">
              {loading ? "Loading configuration…" : "Configuration unavailable."}
            </p>
          )}
        </section>

        <section
          aria-label="Preflight Doctor Checks"
          className="lg:col-span-7 rounded-xl border border-slate-800 bg-slate-900/75 p-5"
        >
          <div className="flex items-center justify-between gap-3 mb-4">
            <div className="flex items-center gap-2">
              <Terminal className="w-4 h-4 text-sky-400" aria-hidden="true" />
              <h2 className="text-xs font-semibold uppercase tracking-wider text-slate-400">
                Preflight Doctor
              </h2>
            </div>
            {preflight && (
              <span
                className={`inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-full border text-xs font-medium ${
                  preflight.ready
                    ? "border-emerald-500/40 bg-emerald-950/50 text-emerald-200"
                    : "border-amber-500/40 bg-amber-950/50 text-amber-200"
                }`}
              >
                {preflight.ready ? (
                  <CheckCircle2 className="w-3.5 h-3.5" aria-hidden="true" />
                ) : (
                  <XCircle className="w-3.5 h-3.5" aria-hidden="true" />
                )}
                <span>
                  {preflight.ready
                    ? "Environment Ready"
                    : "Attention Required"}
                </span>
              </span>
            )}
          </div>

          {preflight ? (
            <ul className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
              {preflight.checks.map((chk) => (
                <li
                  key={chk.name}
                  className={`rounded-lg border p-3 text-xs ${
                    chk.ok
                      ? "border-slate-800 bg-slate-950/60"
                      : "border-rose-500/40 bg-rose-950/20"
                  }`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-mono font-semibold text-slate-100">
                      {chk.name}
                    </span>
                    <span
                      className={`inline-flex items-center gap-1 font-mono text-[11px] font-semibold ${
                        chk.ok ? "text-emerald-300" : "text-rose-300"
                      }`}
                    >
                      {chk.ok ? (
                        <CheckCircle2 className="w-3.5 h-3.5" aria-hidden="true" />
                      ) : (
                        <XCircle className="w-3.5 h-3.5" aria-hidden="true" />
                      )}
                      {chk.ok ? "OK" : "FAIL"}
                    </span>
                  </div>
                  <p className="mt-1 text-slate-400 leading-snug break-words">
                    {chk.detail}
                  </p>
                  {(chk.version || chk.provider) && (
                    <p className="mt-1 font-mono text-[11px] text-slate-500">
                      {chk.provider ? `${chk.provider} · ` : ""}
                      {chk.version ? `v${chk.version}` : ""}
                    </p>
                  )}
                </li>
              ))}
            </ul>
          ) : (
            <p className="text-xs text-slate-400">
              {loading ? "Running environment checks…" : "Preflight unavailable."}
            </p>
          )}
        </section>
      </div>

      <section className="rounded-xl border border-slate-800 bg-slate-900/75 overflow-hidden">
        <div className="px-5 py-4 border-b border-slate-800 flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="text-sm font-semibold text-slate-100">
              Recent Executions ({totalRuns})
            </h2>
            <p className="text-xs text-slate-400">
              Persisted state machine runs in embedded SQLite
            </p>
          </div>

          <div className="flex items-center gap-2 text-xs">
            <button
              type="button"
              onClick={() => void loadRunsOnly(statusFilter, offset)}
              className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-slate-700 bg-slate-950 text-slate-200 hover:bg-slate-800 transition-colors"
            >
              <RefreshCw className="w-3.5 h-3.5" aria-hidden="true" />
              <span>Refresh</span>
            </button>
            <label htmlFor="status-filter" className="text-slate-400 font-medium">
              Filter status:
            </label>
            <select
              id="status-filter"
              value={statusFilter}
              onChange={(e) =>
                void handleStatusFilterChange(e.target.value as RunState | "")
              }
              className="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-slate-100 text-xs font-mono"
            >
              <option value="">All States</option>
              {ALL_RUN_STATES.map((st) => (
                <option key={st} value={st}>
                  {st}
                </option>
              ))}
            </select>
          </div>
        </div>

        {runs.length === 0 ? (
          <div className="p-10 text-center text-sm text-slate-400">
            {loading
              ? "Loading execution history…"
              : "No runs found matching the selected filter. Click 'Run Parity Check' to start your first verification."}
          </div>
        ) : (
          <div
            tabIndex={0}
            role="region"
            aria-labelledby="runs-table-caption"
            className="table-wrapper"
          >
            <table className="w-full text-left text-xs border-collapse">
              <caption id="runs-table-caption" className="sr-only">
                Recent MigrationCore parity verification runs
              </caption>
              <thead className="bg-slate-950 text-slate-400 border-b border-slate-800">
                <tr>
                  <th scope="col" className="px-5 py-3 font-semibold">
                    Run ID
                  </th>
                  <th scope="col" className="px-4 py-3 font-semibold">
                    Status
                  </th>
                  <th scope="col" className="px-4 py-3 font-semibold">
                    Iteration
                  </th>
                  <th scope="col" className="px-4 py-3 font-semibold">
                    Best Parity
                  </th>
                  <th scope="col" className="px-4 py-3 font-semibold">
                    Healing
                  </th>
                  <th scope="col" className="px-4 py-3 font-semibold">
                    Created / Duration
                  </th>
                  <th scope="col" className="px-5 py-3 font-semibold text-right">
                    Actions
                  </th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-800/80">
                {runs.map((item) => {
                  const durationMS =
                    item.finished_at && item.created_at
                      ? new Date(item.finished_at).getTime() -
                        new Date(item.created_at).getTime()
                      : null;
                  return (
                    <tr
                      key={item.id}
                      className="hover:bg-slate-800/40 transition-colors"
                    >
                      <th
                        scope="row"
                        className="px-5 py-3.5 font-mono font-medium text-slate-100 whitespace-nowrap"
                      >
                        <Link
                          href={`/runs/${encodeURIComponent(item.id)}`}
                          className="text-sky-300 hover:text-sky-200 underline underline-offset-4"
                        >
                          {shortId(item.id)}
                        </Link>
                      </th>
                      <td className="px-4 py-3.5">
                        <StatusBadge status={item.status} />
                      </td>
                      <td className="px-4 py-3.5 font-mono tabular-nums text-slate-200">
                        #{item.current_iteration}
                      </td>
                      <td className="px-4 py-3.5 font-mono font-semibold tabular-nums">
                        <span
                          className={
                            item.best_parity_score >=
                            (config?.parsed.min_parity_score ?? 98)
                              ? "text-emerald-300"
                              : item.best_parity_score > 0
                                ? "text-amber-300"
                                : "text-slate-400"
                          }
                        >
                          {formatScore(item.best_parity_score)}
                        </span>
                      </td>
                      <td className="px-4 py-3.5 font-mono tabular-nums text-slate-300">
                        {item.healing_attempts_count}/{item.max_healing_attempts}
                      </td>
                      <td className="px-4 py-3.5 text-slate-300 whitespace-nowrap">
                        <div>{formatDateTime(item.created_at)}</div>
                        {durationMS !== null && (
                          <div className="font-mono text-[11px] text-slate-500 tabular-nums">
                            {formatDurationMs(durationMS)}
                          </div>
                        )}
                      </td>
                      <td className="px-5 py-3.5 text-right whitespace-nowrap">
                        <div className="inline-flex items-center gap-2">
                          <Link
                            href={`/runs/${encodeURIComponent(item.id)}`}
                            className="px-2.5 py-1 rounded-md border border-slate-700 bg-slate-900 hover:bg-slate-800 text-slate-200 font-medium transition-colors"
                          >
                            Open
                          </Link>
                          <Link
                            href={`/runs/${encodeURIComponent(item.id)}/healing`}
                            className="px-2.5 py-1 rounded-md border border-slate-700 bg-slate-900 hover:bg-slate-800 text-sky-300 font-medium transition-colors"
                          >
                            Healing / Export
                          </Link>
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}

        {totalRuns > PAGE_LIMIT && (
          <div className="px-5 py-3 border-t border-slate-800 flex items-center justify-between text-xs text-slate-400">
            <span className="tabular-nums">
              Showing {offset + 1}–{Math.min(offset + runs.length, totalRuns)} of{" "}
              {totalRuns}
            </span>
            <div className="flex items-center gap-2">
              <button
                type="button"
                disabled={offset === 0}
                onClick={() => void handlePage(Math.max(0, offset - PAGE_LIMIT))}
                className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-slate-700 bg-slate-950 text-slate-200 disabled:opacity-40"
              >
                <ChevronLeft className="w-3.5 h-3.5" aria-hidden="true" />
                Prev
              </button>
              <button
                type="button"
                disabled={offset + PAGE_LIMIT >= totalRuns}
                onClick={() => void handlePage(offset + PAGE_LIMIT)}
                className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-slate-700 bg-slate-950 text-slate-200 disabled:opacity-40"
              >
                Next
                <ChevronRight className="w-3.5 h-3.5" aria-hidden="true" />
              </button>
            </div>
          </div>
        )}
      </section>

      <ModalDialog
        open={configModalOpen}
        onClose={() => setConfigModalOpen(false)}
        title="Edit config.yaml"
        maxWidthClass="max-w-4xl"
      >
        <form onSubmit={(e) => void handleSaveConfig(e)} className="space-y-4">
          <p className="text-xs text-slate-400">
            Masked credentials remain safely preserved if left as{" "}
            <code className="font-mono text-sky-300">[REDACTED:SECRET]</code>.
            Saving validates the YAML schema atomically before reloading{" "}
            <code className="font-mono">mc-server</code>.
          </p>

          {configModalError && (
            <div
              role="alert"
              className="rounded-lg border border-rose-500/45 bg-rose-950/60 px-3 py-2 text-xs text-rose-100"
            >
              {configModalError}
            </div>
          )}

          <div>
            <label
              htmlFor="config-yaml-editor"
              className="block text-xs font-medium text-slate-300 mb-1.5"
            >
              config.yaml contents
            </label>
            <textarea
              id="config-yaml-editor"
              value={draftYAML}
              onChange={(e) => setDraftYAML(e.target.value)}
              rows={18}
              spellCheck={false}
              className="w-full rounded-lg border border-slate-700 bg-slate-950 p-3 text-xs font-mono text-slate-100 leading-relaxed"
              required
            />
          </div>

          <div className="flex items-center justify-end gap-2.5">
            <button
              type="button"
              onClick={() => setConfigModalOpen(false)}
              className="px-4 py-2 rounded-lg border border-slate-700 bg-slate-800 text-xs font-medium text-slate-200 hover:bg-slate-700"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={savingConfig}
              className="px-4 py-2 rounded-lg bg-sky-600 hover:bg-sky-500 text-xs font-semibold text-white disabled:opacity-50"
            >
              {savingConfig ? "Validating & Saving…" : "Validate & Save"}
            </button>
          </div>
        </form>
      </ModalDialog>
    </div>
  );
}
