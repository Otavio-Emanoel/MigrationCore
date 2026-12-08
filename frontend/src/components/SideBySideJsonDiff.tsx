import type { JSONDiff } from "@/lib/types";

function prettyJSON(val: unknown): string {
  if (val === null || val === undefined) {
    return "null";
  }
  if (typeof val === "string") {
    return val;
  }
  try {
    return JSON.stringify(val, null, 2);
  } catch {
    return String(val);
  }
}

export function SideBySideJsonDiff({
  legacyBody,
  targetBody,
  legacyStatus,
  targetStatus,
  legacyLatencyMs,
  targetLatencyMs,
  jsonDiffs,
  normalizedFields,
}: {
  legacyBody: unknown;
  targetBody: unknown;
  legacyStatus: number;
  targetStatus: number;
  legacyLatencyMs: number;
  targetLatencyMs: number;
  jsonDiffs: JSONDiff[];
  normalizedFields: string[];
}) {
  const legacyText = prettyJSON(legacyBody);
  const targetText = prettyJSON(targetBody);

  return (
    <div className="space-y-4">
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
        <div className="rounded-xl border border-slate-800 bg-slate-950 overflow-hidden">
          <div className="px-4 py-2.5 border-b border-slate-800 bg-slate-900/90 flex items-center justify-between text-xs">
            <span className="font-semibold text-slate-200">
              LEGACY Response
            </span>
            <div className="flex items-center gap-3 font-mono tabular-nums">
              <span className="px-2 py-0.5 rounded bg-slate-800 text-slate-200">
                HTTP {legacyStatus}
              </span>
              <span className="text-slate-400">
                {legacyLatencyMs.toFixed(1)} ms
              </span>
            </div>
          </div>
          <pre className="p-4 text-xs font-mono leading-relaxed text-slate-200 overflow-x-auto max-h-[420px]">
            {legacyText}
          </pre>
        </div>

        <div className="rounded-xl border border-slate-800 bg-slate-950 overflow-hidden">
          <div className="px-4 py-2.5 border-b border-slate-800 bg-slate-900/90 flex items-center justify-between text-xs">
            <span className="font-semibold text-slate-200">
              TARGET Response
            </span>
            <div className="flex items-center gap-3 font-mono tabular-nums">
              <span
                className={`px-2 py-0.5 rounded ${
                  legacyStatus === targetStatus
                    ? "bg-emerald-950/60 text-emerald-200 border border-emerald-500/35"
                    : "bg-rose-950/60 text-rose-200 border border-rose-500/35"
                }`}
              >
                HTTP {targetStatus}
              </span>
              <span className="text-slate-400">
                {targetLatencyMs.toFixed(1)} ms
              </span>
            </div>
          </div>
          <pre className="p-4 text-xs font-mono leading-relaxed text-slate-200 overflow-x-auto max-h-[420px]">
            {targetText}
          </pre>
        </div>
      </div>

      {normalizedFields.length > 0 && (
        <div className="rounded-lg border border-slate-800 bg-slate-900/60 px-4 py-3 text-xs">
          <span className="font-semibold text-slate-300 mr-2">
            Normalized Dynamic Paths:
          </span>
          <span className="inline-flex flex-wrap gap-1.5 mt-1 sm:mt-0">
            {normalizedFields.map((field) => (
              <code
                key={field}
                className="px-2 py-0.5 rounded bg-slate-800 text-sky-300 border border-slate-700"
              >
                {field}
              </code>
            ))}
          </span>
        </div>
      )}

      <div className="rounded-xl border border-slate-800 bg-slate-900/75 overflow-hidden">
        <div className="px-4 py-2.5 border-b border-slate-800 flex items-center justify-between">
          <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-400">
            Field-Level JSON Diffs ({jsonDiffs.length})
          </h3>
        </div>
        {jsonDiffs.length === 0 ? (
          <p className="p-4 text-xs text-emerald-300">
            All JSON body fields matched after deterministic normalization.
          </p>
        ) : (
          <div className="table-wrapper">
            <table className="w-full text-left text-xs">
              <thead className="bg-slate-950 text-slate-400 border-b border-slate-800">
                <tr>
                  <th scope="col" className="px-4 py-2.5 font-semibold">
                    JSONPath
                  </th>
                  <th scope="col" className="px-4 py-2.5 font-semibold">
                    Kind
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
                {jsonDiffs.map((diff, idx) => (
                  <tr key={`${diff.path}-${idx}`} className="bg-rose-950/15">
                    <td className="px-4 py-2.5 text-slate-100">{diff.path}</td>
                    <td className="px-4 py-2.5 text-amber-300">{diff.kind}</td>
                    <td className="px-4 py-2.5 text-emerald-200 break-all">
                      {prettyJSON(diff.legacy_value)}
                    </td>
                    <td className="px-4 py-2.5 text-rose-200 break-all">
                      {prettyJSON(diff.target_value)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </div>
  );
}
