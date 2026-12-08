import type { DimensionKey, DimensionScore } from "@/lib/types";
import { formatScore } from "@/lib/format";

const DIMENSION_META: ReadonlyArray<{
  key: DimensionKey;
  label: string;
}> = [
  { key: "http", label: "HTTP Contract" },
  { key: "postgres", label: "PostgreSQL" },
  { key: "sqs", label: "SQS / DLQ" },
  { key: "s3", label: "S3 Objects" },
  { key: "dynamodb", label: "DynamoDB" },
  { key: "latency", label: "Latency p95" },
];

export function ParityGauge({
  globalScore,
  bestScore,
  minThreshold,
  blockingMismatches,
  currentIteration,
  healingUsed,
  maxHealing,
  dimensions,
}: {
  globalScore: number;
  bestScore: number;
  minThreshold: number;
  blockingMismatches: number;
  currentIteration: number;
  healingUsed: number;
  maxHealing: number;
  dimensions: Record<DimensionKey, DimensionScore> | null;
}) {
  const meetsThreshold =
    globalScore >= minThreshold && blockingMismatches === 0;

  return (
    <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
      <section className="lg:col-span-4 rounded-xl border border-slate-800 bg-slate-900/75 p-5 flex flex-col justify-between">
        <div>
          <p className="text-xs font-semibold uppercase tracking-wider text-slate-400">
            Global Parity Score
          </p>
          <div className="mt-3 flex items-baseline gap-3">
            <span
              className={`text-4xl font-bold font-mono tabular-nums ${
                meetsThreshold
                  ? "text-emerald-300"
                  : globalScore >= 70
                    ? "text-amber-300"
                    : "text-rose-300"
              }`}
            >
              {formatScore(globalScore)}
            </span>
            <span className="text-xs font-mono text-slate-400">
              Goal &ge; {minThreshold.toFixed(1)}%
            </span>
          </div>
        </div>

        <dl className="mt-5 grid grid-cols-2 gap-3 border-t border-slate-800 pt-4 text-xs">
          <div>
            <dt className="text-slate-400">Best Score</dt>
            <dd className="font-mono font-semibold text-slate-100 tabular-nums mt-0.5">
              {formatScore(bestScore)}
            </dd>
          </div>
          <div>
            <dt className="text-slate-400">Blocking Mismatches</dt>
            <dd
              className={`font-mono font-semibold tabular-nums mt-0.5 ${
                blockingMismatches > 0 ? "text-rose-300" : "text-emerald-300"
              }`}
            >
              {blockingMismatches}
            </dd>
          </div>
          <div>
            <dt className="text-slate-400">Iteration</dt>
            <dd className="font-mono font-semibold text-slate-100 tabular-nums mt-0.5">
              #{currentIteration || 0}
            </dd>
          </div>
          <div>
            <dt className="text-slate-400">Self-Healing</dt>
            <dd className="font-mono font-semibold text-slate-100 tabular-nums mt-0.5">
              {healingUsed}/{maxHealing}
            </dd>
          </div>
        </dl>
      </section>

      <section className="lg:col-span-8 rounded-xl border border-slate-800 bg-slate-900/75 p-5">
        <div className="flex items-center justify-between mb-4">
          <h2 className="text-xs font-semibold uppercase tracking-wider text-slate-400">
            Active Parity Dimensions
          </h2>
          <span className="text-xs text-slate-400">
            Weighted normalization across observed side effects
          </span>
        </div>

        <div className="space-y-3">
          {DIMENSION_META.map(({ key, label }) => {
            const dim = dimensions?.[key];
            const active = dim?.active ?? false;
            const score = dim?.raw_score ?? 0;
            const weightPct = Math.round((dim?.effective_weight ?? 0) * 100);
            const barWidth = active ? Math.max(0, Math.min(100, score)) : 0;

            return (
              <div key={key} className="space-y-1">
                <div className="flex items-center justify-between text-xs gap-3">
                  <div className="flex items-center gap-2 min-w-0">
                    <span className="font-medium text-slate-200">{label}</span>
                    <span className="font-mono text-[11px] text-slate-400 tabular-nums">
                      ({active ? `${weightPct}% eff.` : "inactive"})
                    </span>
                  </div>
                  <div className="flex items-center gap-3 font-mono tabular-nums shrink-0">
                    {active && dim ? (
                      <>
                        <span className="text-slate-400 text-[11px]">
                          {dim.checks_passed}/{dim.checks_total} checks
                        </span>
                        <span
                          className={`font-semibold ${
                            score >= minThreshold
                              ? "text-emerald-300"
                              : score >= 70
                                ? "text-amber-300"
                                : "text-rose-300"
                          }`}
                        >
                          {score.toFixed(1)}%
                        </span>
                      </>
                    ) : (
                      <span className="text-slate-500">N/A</span>
                    )}
                  </div>
                </div>
                <div className="h-2 rounded-full bg-slate-800 overflow-hidden">
                  <div
                    className={`h-full rounded-full transition-all duration-300 ${
                      !active
                        ? "bg-slate-700"
                        : score >= minThreshold
                          ? "bg-emerald-500"
                          : score >= 70
                            ? "bg-amber-400"
                            : "bg-rose-500"
                    }`}
                    style={{ width: `${barWidth}%` }}
                  />
                </div>
              </div>
            );
          })}
        </div>
      </section>
    </div>
  );
}
