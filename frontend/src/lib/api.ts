import type {
  CancelRunResponse,
  ConfigResponse,
  ExportBranchResponse,
  HealingTimelineResponse,
  HealthResponse,
  ParityReport,
  PreflightReport,
  ProblemDetails,
  RunCreatedResponse,
  RunDetail,
  RunListResponse,
  RunState,
  TestPlan,
  WorktreeDeleteResponse,
} from "./types";

export const API_BASE_URL =
  process.env.NEXT_PUBLIC_API_BASE_URL?.replace(/\/+$/, "") ||
  "http://127.0.0.1:8080/api/v1";

export class ApiError extends Error {
  readonly status: number;
  readonly problem: ProblemDetails;

  constructor(status: number, problem: ProblemDetails) {
    super(problem.detail || problem.title || `HTTP ${status}`);
    this.name = "ApiError";
    this.status = status;
    this.problem = problem;
  }
}

async function requestJSON<T>(path: string, init?: RequestInit): Promise<T> {
  const response = await fetch(`${API_BASE_URL}${path}`, {
    ...init,
    cache: "no-store",
    headers: {
      "Content-Type": "application/json",
      ...(init?.headers ?? {}),
    },
  });

  if (!response.ok) {
    let problem: ProblemDetails = {
      type: "https://migrationcore.local/problems/http-error",
      title: response.statusText || "Request failed",
      status: response.status,
      detail: `Server returned HTTP ${response.status}`,
      instance: path,
      error_code: `HTTP_${response.status}`,
    };
    try {
      const parsed = (await response.json()) as Partial<ProblemDetails>;
      if (parsed && typeof parsed === "object") {
        problem = {
          ...problem,
          ...parsed,
          status: response.status,
        };
      }
    } catch {
      // Fallback problem details already set.
    }
    throw new ApiError(response.status, problem);
  }

  return (await response.json()) as T;
}

export function getHealth(): Promise<HealthResponse> {
  return requestJSON<HealthResponse>("/health");
}

export function getPreflight(): Promise<PreflightReport> {
  return requestJSON<PreflightReport>("/preflight");
}

export function getConfig(): Promise<ConfigResponse> {
  return requestJSON<ConfigResponse>("/config");
}

export function updateConfig(rawYAML: string): Promise<ConfigResponse> {
  return requestJSON<ConfigResponse>("/config", {
    method: "PUT",
    body: JSON.stringify({ raw_yaml: rawYAML }),
  });
}

export function listRuns(params?: {
  status?: RunState | "";
  limit?: number;
  offset?: number;
}): Promise<RunListResponse> {
  const sp = new URLSearchParams();
  if (params?.status) {
    sp.set("status", params.status);
  }
  if (typeof params?.limit === "number") {
    sp.set("limit", String(params.limit));
  }
  if (typeof params?.offset === "number") {
    sp.set("offset", String(params.offset));
  }
  const qs = sp.toString();
  return requestJSON<RunListResponse>(qs ? `/runs?${qs}` : "/runs");
}

export function createRun(overrideMaxHealingAttempts?: number): Promise<RunCreatedResponse> {
  const body: Record<string, unknown> = { trigger: "ui" };
  if (typeof overrideMaxHealingAttempts === "number") {
    body.override_max_healing_attempts = overrideMaxHealingAttempts;
  }
  return requestJSON<RunCreatedResponse>("/runs", {
    method: "POST",
    body: JSON.stringify(body),
  });
}

export function getRun(runId: string): Promise<RunDetail> {
  return requestJSON<RunDetail>(`/runs/${encodeURIComponent(runId)}`);
}

export function cancelRun(runId: string): Promise<CancelRunResponse> {
  return requestJSON<CancelRunResponse>(`/runs/${encodeURIComponent(runId)}/cancel`, {
    method: "POST",
  });
}

export function getRunPlan(runId: string): Promise<TestPlan> {
  return requestJSON<TestPlan>(`/runs/${encodeURIComponent(runId)}/plan`);
}

export function getIterationReport(
  runId: string,
  iteration: number,
  filters?: { onlyFailed?: boolean; caseId?: string },
): Promise<ParityReport> {
  const sp = new URLSearchParams();
  if (filters?.onlyFailed) {
    sp.set("only_failed", "true");
  }
  if (filters?.caseId) {
    sp.set("case_id", filters.caseId);
  }
  const qs = sp.toString();
  const base = `/runs/${encodeURIComponent(runId)}/iterations/${iteration}/report`;
  return requestJSON<ParityReport>(qs ? `${base}?${qs}` : base);
}

export function getHealingTimeline(runId: string): Promise<HealingTimelineResponse> {
  return requestJSON<HealingTimelineResponse>(`/runs/${encodeURIComponent(runId)}/healing`);
}

export function exportPatchBranch(
  runId: string,
  branchName: string,
): Promise<ExportBranchResponse> {
  return requestJSON<ExportBranchResponse>(
    `/runs/${encodeURIComponent(runId)}/export-patch`,
    {
      method: "POST",
      body: JSON.stringify({
        mode: "create_branch",
        branch_name: branchName,
      }),
    },
  );
}

export async function downloadPatchFile(runId: string): Promise<{
  filename: string;
  content: string;
}> {
  const response = await fetch(
    `${API_BASE_URL}/runs/${encodeURIComponent(runId)}/export-patch`,
    {
      method: "POST",
      cache: "no-store",
      headers: {
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ mode: "download_patch" }),
    },
  );

  if (!response.ok) {
    let problem: ProblemDetails = {
      type: "https://migrationcore.local/problems/patch-export-failed",
      title: response.statusText || "Patch export failed",
      status: response.status,
      detail: `Server returned HTTP ${response.status}`,
      instance: `/runs/${runId}/export-patch`,
      error_code: `HTTP_${response.status}`,
    };
    try {
      const parsed = (await response.json()) as Partial<ProblemDetails>;
      problem = { ...problem, ...parsed, status: response.status };
    } catch {
      // Fallback intact.
    }
    throw new ApiError(response.status, problem);
  }

  const disposition = response.headers.get("Content-Disposition") ?? "";
  const match = /filename="?([^"]+)"?/i.exec(disposition);
  const filename = match?.[1] || `migrationcore-${runId.slice(0, 8)}.patch`;
  const content = await response.text();
  return { filename, content };
}

export function deleteWorktree(runId: string): Promise<WorktreeDeleteResponse> {
  return requestJSON<WorktreeDeleteResponse>(
    `/runs/${encodeURIComponent(runId)}/worktree`,
    {
      method: "DELETE",
    },
  );
}

export function getRunEventsURL(runId: string, afterSeq?: number): string {
  const base = `${API_BASE_URL}/runs/${encodeURIComponent(runId)}/events`;
  if (typeof afterSeq === "number" && afterSeq > 0) {
    return `${base}?after_seq=${afterSeq}`;
  }
  return base;
}
