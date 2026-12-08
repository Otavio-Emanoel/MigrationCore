"use client";

import Link from "next/link";
import { useParams } from "next/navigation";
import { useCallback, useEffect, useState } from "react";
import {
  AlertCircle,
  ArrowLeft,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Download,
  GitBranch,
  Trash2,
} from "lucide-react";
import { ModalDialog } from "@/components/ModalDialog";
import { StatusBadge } from "@/components/StatusBadge";
import { UnifiedDiffViewer } from "@/components/UnifiedDiffViewer";
import {
  ApiError,
  deleteWorktree,
  downloadPatchFile,
  exportPatchBranch,
  getHealingTimeline,
  getRun,
} from "@/lib/api";
import { formatDurationMs, formatScore, shortId, shortSha } from "@/lib/format";
import {
  TERMINAL_STATES,
  type ExportBranchResponse,
  type HealingTimelineResponse,
  type RunDetail,
} from "@/lib/types";

export default function HealingTimelinePage() {
  const params = useParams<{ runId: string }>();
  const runId = params.runId;

  const [run, setRun] = useState<RunDetail | null>(null);
  const [timeline, setTimeline] = useState<HealingTimelineResponse | null>(null);
  const [expandedDiff, setExpandedDiff] = useState<Record<number, boolean>>({});
  const [expandedDiag, setExpandedDiag] = useState<Record<number, boolean>>({});

  const [exportMode, setExportMode] = useState<"create_branch" | "download_patch">(
    "create_branch",
  );
  const [branchName, setBranchName] = useState("");
  const [exporting, setExporting] = useState(false);
  const [exportResult, setExportResult] = useState<ExportBranchResponse | null>(
    null,
  );
  const [discardOpen, setDiscardOpen] = useState(false);
  const [discarding, setDiscarding] = useState(false);

  const [loading, setLoading] = useState(true);
  const [errorBanner, setErrorBanner] = useState<string | null>(null);
  const [noticeBanner, setNoticeBanner] = useState<string | null>(null);

  const loadData = useCallback(async () => {
    try {
      const [detail, healRes] = await Promise.all([
        getRun(runId),
        getHealingTimeline(runId),
      ]);
      setRun(detail);
      setTimeline(healRes);
      setBranchName((prev) => {
        if (prev.trim() !== "") return prev;
        const slug = detail.project_name
          .toLowerCase()
          .replace(/[^a-z0-9-_]+/g, "-")
          .replace(/^-+|-+$/g, "");
        return `migrationcore/${slug || "parity"}-${detail.id.slice(0, 8)}`;
      });
      setErrorBanner(null);
    } catch (err) {
      setErrorBanner(
        err instanceof Error
          ? err.message
          : "Failed to load self-healing timeline",
      );
    } finally {
      setLoading(false);
    }
  }, [runId]);

  useEffect(() => {
    void loadData();
  }, [loadData]);

  const handleConfirmExport = async (e: React.FormEvent) => {
    e.preventDefault();
    setExporting(true);
    setErrorBanner(null);
    setNoticeBanner(null);
    try {
      if (exportMode === "create_branch") {
        const res = await exportPatchBranch(runId, branchName.trim());
        setExportResult(res);
        setNoticeBanner(
          `Created branch ${res.branch_name} (${res.files_changed} changed files).`,
        );
      } else {
        const file = await downloadPatchFile(runId);
        const blob = new Blob([file.content], { type: "text/x-diff;charset=utf-8" });
        const url = URL.createObjectURL(blob);
        const a = document.createElement("a");
        a.href = url;
        a.download = file.filename;
        document.body.appendChild(a);
        a.click();
        a.remove();
        URL.revokeObjectURL(url);
        setNoticeBanner(`Downloaded patch ${file.filename}.`);
      }
    } catch (err) {
      if (err instanceof ApiError) {
        setErrorBanner(`${err.problem.error_code}: ${err.problem.detail}`);
      } else {
        setErrorBanner(
          err instanceof Error ? err.message : "Export action failed",
        );
      }
    } finally {
      setExporting(false);
    }
  };

  const handleDiscardWorktree = async () => {
    setDiscarding(true);
    setErrorBanner(null);
    setNoticeBanner(null);
    try {
      const res = await deleteWorktree(runId);
      setDiscardOpen(false);
      setNoticeBanner(res.message);
      await loadData();
    } catch (err) {
      if (err instanceof ApiError) {
        setErrorBanner(`${err.problem.error_code}: ${err.problem.detail}`);
      } else {
        setErrorBanner(
          err instanceof Error ? err.message : "Failed to discard worktree",
        );
      }
    } finally {
      setDiscarding(false);
    }
  };

  const isTerminal = run ? TERMINAL_STATES.has(run.status) : false;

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
            <code className="font-mono text-slate-300">{shortId(runId)}</code>
          </div>
          <div className="flex flex-wrap items-center gap-3">
            <h1 className="text-xl sm:text-2xl font-bold tracking-tight text-slate-100">
              Self-Healing Timeline
            </h1>
            {run && <StatusBadge status={run.status} />}
          </div>
        </div>

        {timeline && (
          <div className="flex flex-wrap items-center gap-2 text-xs font-mono text-slate-300">
            <span className="px-2.5 py-1 rounded border border-slate-800 bg-slate-900">
              Base: {shortSha(timeline.target_base_sha)}
            </span>
            <span className="px-2.5 py-1 rounded border border-slate-800 bg-slate-900 text-emerald-300">
              Best: {shortSha(timeline.target_best_sha)}
            </span>
          </div>
        )}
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

      {run && timeline ? (
        <>
          <section className="space-y-4">
            {run.iterations.length > 0 && (
              <div className="rounded-xl border border-slate-800 bg-slate-900/75 p-4">
                <h2 className="text-xs font-semibold uppercase tracking-wider text-slate-400 mb-3">
                  Iteration Score Progression
                </h2>
                <ol className="flex flex-wrap items-center gap-3 text-xs font-mono">
                  {run.iterations.map((it) => (
                    <li
                      key={it.iteration_number}
                      className="rounded-lg border border-slate-800 bg-slate-950 px-3 py-2 flex items-center gap-2.5"
                    >
                      <span className="text-slate-400">
                        Iter #{it.iteration_number}
                      </span>
                      <span className="text-slate-500">
                        ({shortSha(it.commit_sha)})
                      </span>
                      <span
                        className={`font-semibold tabular-nums ${
                          it.status === "PASSED"
                            ? "text-emerald-300"
                            : "text-amber-300"
                        }`}
                      >
                        {formatScore(it.parity_score)}
                      </span>
                      <span className="text-slate-500">
                        {it.blocking_mismatches} blocking
                      </span>
                    </li>
                  ))}
                </ol>
              </div>
            )}

            {timeline.attempts.length === 0 ? (
              <div className="rounded-xl border border-slate-800 bg-slate-900/75 p-8 text-center text-sm text-slate-400">
                No BYO-CLI self-healing attempts were required or executed for
                this run.
              </div>
            ) : (
              <ol className="space-y-4">
                {timeline.attempts.map((att) => {
                  const diffOpen = Boolean(expandedDiff[att.attempt_number]);
                  const diagOpen = Boolean(expandedDiag[att.attempt_number]);
                  return (
                    <li
                      key={att.attempt_number}
                      className="rounded-xl border border-slate-800 bg-slate-900/75 p-5 space-y-4"
                    >
                      <div className="flex flex-wrap items-center justify-between gap-3">
                        <div className="flex flex-wrap items-center gap-3">
                          <span className="text-sm font-semibold text-slate-100">
                            Attempt #{att.attempt_number}
                          </span>
                          <StatusBadge status={att.status} />
                          <span className="text-xs font-mono text-slate-400">
                            Iteration #{att.iteration_number} · {att.provider} (
                            {att.model}) · {formatDurationMs(att.duration_ms)}
                          </span>
                        </div>
                        <div className="text-xs font-mono tabular-nums text-slate-300">
                          <span className="text-emerald-300">
                            +{att.lines_added}
                          </span>{" "}
                          /{" "}
                          <span className="text-rose-300">
                            -{att.lines_removed}
                          </span>{" "}
                          lines · Commit:{" "}
                          {shortSha(
                            att.resulting_commit_sha ?? att.base_commit_sha,
                          )}
                        </div>
                      </div>

                      {att.rollback_reason && (
                        <div className="rounded-lg border border-orange-500/40 bg-orange-950/35 px-3.5 py-2.5 text-xs font-mono text-orange-100">
                          <strong>Rollback / Rejection Reason:</strong>{" "}
                          {att.rollback_reason}
                        </div>
                      )}

                      <div className="flex flex-wrap items-center gap-2 text-xs">
                        <span className="text-slate-400">Modified files:</span>
                        {att.files_modified.length === 0 ? (
                          <span className="font-mono text-slate-500">none</span>
                        ) : (
                          att.files_modified.map((file) => (
                            <code
                              key={file}
                              className="px-2 py-0.5 rounded bg-slate-950 border border-slate-800 font-mono text-sky-300"
                            >
                              {file}
                            </code>
                          ))
                        )}
                      </div>

                      <div className="flex flex-wrap items-center gap-2.5 pt-1">
                        <button
                          type="button"
                          aria-expanded={diffOpen}
                          onClick={() =>
                            setExpandedDiff((prev) => ({
                              ...prev,
                              [att.attempt_number]: !diffOpen,
                            }))
                          }
                          className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-slate-700 bg-slate-950 hover:bg-slate-800 text-xs font-medium text-slate-200 transition-colors"
                        >
                          {diffOpen ? (
                            <ChevronUp className="w-3.5 h-3.5" aria-hidden="true" />
                          ) : (
                            <ChevronDown className="w-3.5 h-3.5" aria-hidden="true" />
                          )}
                          <span>Expand Git Diff</span>
                        </button>

                        {att.diagnostic && (
                          <button
                            type="button"
                            aria-expanded={diagOpen}
                            onClick={() =>
                              setExpandedDiag((prev) => ({
                                ...prev,
                                [att.attempt_number]: !diagOpen,
                              }))
                            }
                            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-slate-700 bg-slate-950 hover:bg-slate-800 text-xs font-medium text-slate-200 transition-colors"
                          >
                            {diagOpen ? (
                              <ChevronUp className="w-3.5 h-3.5" aria-hidden="true" />
                            ) : (
                              <ChevronDown className="w-3.5 h-3.5" aria-hidden="true" />
                            )}
                            <span>Diagnostic Payload</span>
                          </button>
                        )}
                      </div>

                      {diffOpen && <UnifiedDiffViewer diff={att.patch_diff} />}

                      {diagOpen && att.diagnostic && (
                        <pre className="rounded-lg border border-slate-800 bg-slate-950 p-4 text-xs font-mono text-slate-200 overflow-x-auto max-h-96">
                          {JSON.stringify(att.diagnostic, null, 2)}
                        </pre>
                      )}
                    </li>
                  );
                })}
              </ol>
            )}
          </section>

          <section className="rounded-xl border border-slate-800 bg-slate-900/75 p-5 space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div>
                <h2 className="text-sm font-semibold text-slate-100">
                  Final Patch Export &amp; Worktree Lifecycle
                </h2>
                <p className="text-xs text-slate-400 mt-0.5">
                  Isolated worktree:{" "}
                  <code className="font-mono text-slate-300">
                    {timeline.worktree_available
                      ? timeline.worktree_path
                      : "cleaned up / not preserved"}
                  </code>
                </p>
              </div>

              {timeline.worktree_available && isTerminal && (
                <button
                  type="button"
                  onClick={() => setDiscardOpen(true)}
                  className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-rose-500/40 bg-rose-950/40 hover:bg-rose-950/70 text-xs font-medium text-rose-200 transition-colors"
                >
                  <Trash2 className="w-3.5 h-3.5" aria-hidden="true" />
                  <span>Discard Worktree</span>
                </button>
              )}
            </div>

            {!isTerminal ? (
              <p className="text-xs text-amber-300">
                Patch export and worktree cleanup become available once the run
                reaches a terminal state.
              </p>
            ) : (
              <form
                onSubmit={(e) => void handleConfirmExport(e)}
                className="space-y-4 border-t border-slate-800 pt-4"
              >
                <fieldset className="space-y-3">
                  <legend className="text-xs font-semibold uppercase tracking-wider text-slate-400">
                    Export Mode ({shortSha(timeline.target_base_sha)} &rarr;{" "}
                    {shortSha(timeline.target_best_sha)})
                  </legend>

                  <label className="flex items-start gap-2.5 text-xs cursor-pointer">
                    <input
                      type="radio"
                      name="export-mode"
                      value="create_branch"
                      checked={exportMode === "create_branch"}
                      onChange={() => setExportMode("create_branch")}
                      className="mt-0.5"
                    />
                    <div className="flex-1 space-y-2">
                      <span className="font-medium text-slate-100 inline-flex items-center gap-1.5">
                        <GitBranch className="w-3.5 h-3.5 text-sky-400" aria-hidden="true" />
                        Create non-default branch in target repository
                      </span>
                      {exportMode === "create_branch" && (
                        <div>
                          <label
                            htmlFor="branch-name-input"
                            className="sr-only"
                          >
                            Target branch name
                          </label>
                          <input
                            id="branch-name-input"
                            type="text"
                            value={branchName}
                            onChange={(e) => setBranchName(e.target.value)}
                            className="w-full max-w-md rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 font-mono text-xs text-slate-100"
                            required
                          />
                        </div>
                      )}
                    </div>
                  </label>

                  <label className="flex items-center gap-2.5 text-xs cursor-pointer">
                    <input
                      type="radio"
                      name="export-mode"
                      value="download_patch"
                      checked={exportMode === "download_patch"}
                      onChange={() => setExportMode("download_patch")}
                    />
                    <span className="font-medium text-slate-100 inline-flex items-center gap-1.5">
                      <Download className="w-3.5 h-3.5 text-sky-400" aria-hidden="true" />
                      Download unified .patch file
                    </span>
                  </label>
                </fieldset>

                <div className="flex items-center justify-end">
                  <button
                    type="submit"
                    disabled={exporting || !timeline.target_best_sha}
                    className="inline-flex items-center gap-2 px-4 py-2 rounded-lg bg-sky-600 hover:bg-sky-500 text-xs font-semibold text-white disabled:opacity-50 transition-colors"
                  >
                    <span>
                      {exporting ? "Exporting…" : "Confirm Export"}
                    </span>
                  </button>
                </div>

                {exportResult && (
                  <div className="rounded-lg border border-emerald-500/35 bg-emerald-950/35 p-3 text-xs font-mono text-emerald-100">
                    Branch <strong>{exportResult.branch_name}</strong> created at{" "}
                    {shortSha(exportResult.exported_commit_sha)} (
                    {exportResult.files_changed} files changed from{" "}
                    {shortSha(exportResult.base_commit_sha)}).
                  </div>
                )}
              </form>
            )}
          </section>

          <ModalDialog
            open={discardOpen}
            onClose={() => setDiscardOpen(false)}
            title="Discard preserved worktree?"
            maxWidthClass="max-w-lg"
          >
            <div className="space-y-4">
              <p className="text-xs text-slate-300 leading-relaxed">
                This will permanently remove the isolated worktree directory{" "}
                <code className="font-mono text-rose-300 break-all">
                  {timeline.worktree_path}
                </code>{" "}
                and prune Git worktree metadata. Exported branches remain intact.
              </p>

              <div className="flex items-center justify-end gap-2.5">
                <button
                  type="button"
                  autoFocus
                  onClick={() => setDiscardOpen(false)}
                  className="px-4 py-2 rounded-lg border border-slate-700 bg-slate-800 text-xs font-medium text-slate-200 hover:bg-slate-700"
                >
                  Cancel
                </button>
                <button
                  type="button"
                  disabled={discarding}
                  onClick={() => void handleDiscardWorktree()}
                  className="px-4 py-2 rounded-lg bg-rose-600 hover:bg-rose-500 text-xs font-semibold text-white disabled:opacity-50"
                >
                  {discarding ? "Removing…" : "Discard Worktree"}
                </button>
              </div>
            </div>
          </ModalDialog>
        </>
      ) : (
        <div className="rounded-xl border border-slate-800 bg-slate-900/75 p-10 text-center text-sm text-slate-400">
          {loading
            ? "Loading self-healing timeline…"
            : "Self-healing timeline unavailable."}
        </div>
      )}
    </div>
  );
}
