"use client";

import { useState } from "react";
import { Check, Copy } from "lucide-react";

export function UnifiedDiffViewer({ diff }: { diff: string }) {
  const [copied, setCopied] = useState(false);

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(diff);
      setCopied(true);
      setTimeout(() => setCopied(false), 1800);
    } catch {
      // Clipboard unavailable.
    }
  };

  if (!diff.trim()) {
    return (
      <div className="rounded-lg border border-slate-800 bg-slate-950 p-4 text-xs font-mono text-slate-400">
        No unified diff lines captured for this attempt.
      </div>
    );
  }

  const lines = diff.split("\n");

  return (
    <div className="rounded-lg border border-slate-800 bg-slate-950 overflow-hidden">
      <div className="flex items-center justify-between px-3 py-2 border-b border-slate-800 bg-slate-900/70">
        <span className="text-xs font-mono text-slate-400">
          Unified Git Diff ({lines.length} lines)
        </span>
        <button
          type="button"
          onClick={() => void handleCopy()}
          className="inline-flex items-center gap-1.5 text-xs text-slate-300 hover:text-white px-2 py-1 rounded border border-slate-700 hover:bg-slate-800 transition-colors"
        >
          {copied ? (
            <>
              <Check className="w-3.5 h-3.5 text-emerald-400" aria-hidden="true" />
              <span>Copied</span>
            </>
          ) : (
            <>
              <Copy className="w-3.5 h-3.5" aria-hidden="true" />
              <span>Copy diff</span>
            </>
          )}
        </button>
      </div>
      <div className="overflow-x-auto max-h-[460px] text-xs font-mono leading-5">
        {lines.map((line, idx) => {
          let rowClass = "text-slate-300";
          if (
            line.startsWith("diff --git") ||
            line.startsWith("index ") ||
            line.startsWith("--- ") ||
            line.startsWith("+++ ")
          ) {
            rowClass = "bg-slate-900/80 text-sky-300 font-semibold";
          } else if (line.startsWith("@@")) {
            rowClass = "bg-indigo-950/40 text-indigo-300";
          } else if (line.startsWith("+")) {
            rowClass = "bg-emerald-950/45 text-emerald-200";
          } else if (line.startsWith("-")) {
            rowClass = "bg-rose-950/45 text-rose-200";
          }

          return (
            <div key={idx} className={`flex px-3 whitespace-pre ${rowClass}`}>
              <span className="select-none w-10 shrink-0 text-slate-600 text-right pr-3 tabular-nums">
                {idx + 1}
              </span>
              <span className="flex-1">{line === "" ? " " : line}</span>
            </div>
          );
        })}
      </div>
    </div>
  );
}
