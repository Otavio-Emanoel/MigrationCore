import {
  Ban,
  CheckCircle2,
  Clock,
  FlaskConical,
  Loader2,
  RotateCcw,
  Search,
  ShieldAlert,
  Wrench,
  XCircle,
} from "lucide-react";
import type { HealingStatus, RunState } from "@/lib/types";

type BadgeValue = RunState | HealingStatus;

interface BadgeMeta {
  classes: string;
  label: string;
  kind:
    | "idle"
    | "active"
    | "heal"
    | "rollback"
    | "verified"
    | "failed"
    | "cancelled";
}

const BADGE_MAP: Record<BadgeValue, BadgeMeta> = {
  IDLE: {
    classes: "border-slate-600 bg-slate-800/80 text-slate-200",
    label: "IDLE",
    kind: "idle",
  },
  PREFLIGHT: {
    classes: "border-sky-500/40 bg-sky-950/60 text-sky-200",
    label: "PREFLIGHT",
    kind: "active",
  },
  DISCOVERING: {
    classes: "border-sky-500/40 bg-sky-950/60 text-sky-200",
    label: "DISCOVERING",
    kind: "active",
  },
  PROVISIONING: {
    classes: "border-indigo-500/40 bg-indigo-950/60 text-indigo-200",
    label: "PROVISIONING",
    kind: "active",
  },
  VALIDATING: {
    classes: "border-cyan-500/40 bg-cyan-950/60 text-cyan-200",
    label: "VALIDATING",
    kind: "active",
  },
  EVALUATING: {
    classes: "border-cyan-500/40 bg-cyan-950/60 text-cyan-200",
    label: "EVALUATING",
    kind: "active",
  },
  HEALING_PREPARE: {
    classes: "border-amber-500/40 bg-amber-950/60 text-amber-200",
    label: "HEALING_PREPARE",
    kind: "heal",
  },
  HEALING_RUNNING: {
    classes: "border-amber-500/45 bg-amber-950/70 text-amber-200",
    label: "HEALING_RUNNING",
    kind: "heal",
  },
  ROLLING_BACK: {
    classes: "border-orange-500/45 bg-orange-950/70 text-orange-200",
    label: "ROLLING_BACK",
    kind: "rollback",
  },
  VERIFIED: {
    classes: "border-emerald-500/45 bg-emerald-950/60 text-emerald-200",
    label: "VERIFIED",
    kind: "verified",
  },
  FAILED: {
    classes: "border-rose-500/45 bg-rose-950/65 text-rose-200",
    label: "FAILED",
    kind: "failed",
  },
  CANCELLED: {
    classes: "border-slate-500/50 bg-slate-800/90 text-slate-300",
    label: "CANCELLED",
    kind: "cancelled",
  },
  RUNNING: {
    classes: "border-amber-500/45 bg-amber-950/60 text-amber-200",
    label: "RUNNING",
    kind: "heal",
  },
  APPLIED: {
    classes: "border-emerald-500/45 bg-emerald-950/60 text-emerald-200",
    label: "APPLIED",
    kind: "verified",
  },
  ROLLED_BACK: {
    classes: "border-orange-500/45 bg-orange-950/65 text-orange-200",
    label: "ROLLED_BACK",
    kind: "rollback",
  },
  POLICY_VIOLATION: {
    classes: "border-rose-500/45 bg-rose-950/65 text-rose-200",
    label: "POLICY_VIOLATION",
    kind: "failed",
  },
  TIMED_OUT: {
    classes: "border-rose-500/45 bg-rose-950/65 text-rose-200",
    label: "TIMED_OUT",
    kind: "failed",
  },
};

function renderBadgeIcon(status: BadgeValue, kind: BadgeMeta["kind"]) {
  if (status === "DISCOVERING") {
    return <Search className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />;
  }
  if (status === "VALIDATING") {
    return <FlaskConical className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />;
  }
  if (status === "POLICY_VIOLATION") {
    return <ShieldAlert className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />;
  }
  switch (kind) {
    case "verified":
      return <CheckCircle2 className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />;
    case "failed":
      return <XCircle className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />;
    case "cancelled":
      return <Ban className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />;
    case "rollback":
      return <RotateCcw className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />;
    case "heal":
      return <Wrench className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />;
    case "active":
      return (
        <Loader2 className="w-3.5 h-3.5 shrink-0 animate-spin" aria-hidden="true" />
      );
    default:
      return <Clock className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />;
  }
}

export function StatusBadge({ status }: { status: BadgeValue }) {
  const meta = BADGE_MAP[status] ?? BADGE_MAP.IDLE;
  return (
    <span
      className={`inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-full border text-xs font-mono font-medium whitespace-nowrap ${meta.classes}`}
    >
      {renderBadgeIcon(status, meta.kind)}
      <span>{meta.label}</span>
    </span>
  );
}
