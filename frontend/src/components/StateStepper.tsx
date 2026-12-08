import { Check, CircleDot, X } from "lucide-react";
import type { RunState, StateTransition } from "@/lib/types";

interface PipelineStage {
  id: string;
  label: string;
  states: RunState[];
}

const STAGES: PipelineStage[] = [
  { id: "preflight", label: "Preflight", states: ["PREFLIGHT"] },
  { id: "discover", label: "Discover", states: ["DISCOVERING"] },
  { id: "provision", label: "Twin + tflocal", states: ["PROVISIONING"] },
  { id: "validate", label: "Validate", states: ["VALIDATING"] },
  { id: "evaluate", label: "Evaluate", states: ["EVALUATING"] },
  {
    id: "heal",
    label: "Self-Heal",
    states: ["HEALING_PREPARE", "HEALING_RUNNING", "ROLLING_BACK"],
  },
  {
    id: "terminal",
    label: "Outcome",
    states: ["VERIFIED", "FAILED", "CANCELLED"],
  },
];

export function StateStepper({
  currentState,
  transitions,
}: {
  currentState: RunState;
  transitions: StateTransition[];
}) {
  const visitedStates = new Set<RunState>(["IDLE"]);
  for (const t of transitions) {
    visitedStates.add(t.from_state);
    visitedStates.add(t.to_state);
  }
  visitedStates.add(currentState);

  return (
    <section
      aria-label="Execution Pipeline Progress"
      className="rounded-xl border border-slate-800 bg-slate-900/75 p-4"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 mb-3">
        <h2 className="text-xs font-semibold uppercase tracking-wider text-slate-400">
          State Machine Pipeline (12-State Engine)
        </h2>
        <span className="text-xs font-mono text-slate-400">
          Active: <strong className="text-slate-100">{currentState}</strong>
        </span>
      </div>

      <ol className="grid grid-cols-2 sm:grid-cols-4 lg:grid-cols-7 gap-2">
        {STAGES.map((stage, idx) => {
          const isCurrent = stage.states.includes(currentState);
          const wasVisited = stage.states.some((s) => visitedStates.has(s));
          const isVerified = isCurrent && currentState === "VERIFIED";
          const isFailed =
            isCurrent &&
            (currentState === "FAILED" || currentState === "CANCELLED");
          const isRollback = isCurrent && currentState === "ROLLING_BACK";

          let boxStyle = "border-slate-800 bg-slate-950/60 text-slate-500";
          let iconEl = (
            <span className="text-[11px] font-mono text-slate-500">
              {idx + 1}
            </span>
          );

          if (isVerified) {
            boxStyle =
              "border-emerald-500/50 bg-emerald-950/50 text-emerald-100";
            iconEl = (
              <Check className="w-3.5 h-3.5 text-emerald-400" aria-hidden="true" />
            );
          } else if (isFailed) {
            boxStyle = "border-rose-500/50 bg-rose-950/50 text-rose-100";
            iconEl = <X className="w-3.5 h-3.5 text-rose-400" aria-hidden="true" />;
          } else if (isRollback) {
            boxStyle = "border-orange-500/50 bg-orange-950/50 text-orange-100";
            iconEl = (
              <CircleDot
                className="w-3.5 h-3.5 text-orange-400"
                aria-hidden="true"
              />
            );
          } else if (isCurrent) {
            boxStyle = "border-sky-500/60 bg-sky-950/60 text-sky-100";
            iconEl = (
              <CircleDot
                className="w-3.5 h-3.5 text-sky-400"
                aria-hidden="true"
              />
            );
          } else if (wasVisited) {
            boxStyle =
              "border-emerald-500/25 bg-emerald-950/20 text-emerald-200";
            iconEl = (
              <Check
                className="w-3.5 h-3.5 text-emerald-400"
                aria-hidden="true"
              />
            );
          }

          return (
            <li
              key={stage.id}
              aria-current={isCurrent ? "step" : undefined}
              className={`rounded-lg border px-3 py-2 flex items-center gap-2.5 ${boxStyle}`}
            >
              <span className="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-full border border-current/30 bg-slate-950/50">
                {iconEl}
              </span>
              <span className="text-xs font-medium truncate">
                {stage.id === "terminal" && isCurrent
                  ? currentState
                  : stage.label}
              </span>
            </li>
          );
        })}
      </ol>
    </section>
  );
}
