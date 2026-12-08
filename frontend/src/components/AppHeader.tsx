"use client";

import Link from "next/link";
import { useEffect, useState } from "react";
import { Activity, Cpu } from "lucide-react";
import { getHealth } from "@/lib/api";
import type { HealthResponse } from "@/lib/types";

export function AppHeader() {
  const [health, setHealth] = useState<HealthResponse | null>(null);
  const [offline, setOffline] = useState(false);

  useEffect(() => {
    let active = true;
    const poll = async () => {
      try {
        const res = await getHealth();
        if (active) {
          setHealth(res);
          setOffline(false);
        }
      } catch {
        if (active) {
          setOffline(true);
        }
      }
    };
    void poll();
    const timer = setInterval(poll, 30_000);
    return () => {
      active = false;
      clearInterval(timer);
    };
  }, []);

  return (
    <header className="border-b border-slate-800 bg-slate-950/90 backdrop-blur sticky top-0 z-30">
      <div className="max-w-[1380px] mx-auto px-4 sm:px-6 lg:px-8 h-14 flex items-center justify-between gap-4">
        <div className="flex items-center gap-6 min-w-0">
          <Link
            href="/"
            className="flex items-center gap-2.5 text-slate-100 font-semibold tracking-tight hover:text-sky-300 transition-colors"
          >
            <span className="inline-flex h-8 w-8 items-center justify-center rounded-lg bg-sky-500/15 border border-sky-500/30 text-sky-400">
              <Cpu className="w-4 h-4" aria-hidden="true" />
            </span>
            <span className="truncate">MigrationCore</span>
            <span className="hidden sm:inline-block text-xs font-mono text-slate-400 border border-slate-800 bg-slate-900 px-1.5 py-0.5 rounded">
              v{health?.version ?? "0.1.0"}
            </span>
          </Link>

          <nav aria-label="Primary" className="flex items-center gap-1">
            <Link
              href="/"
              className="px-3 py-1.5 rounded-md text-sm font-medium text-slate-300 hover:text-white hover:bg-slate-800/70 transition-colors"
            >
              Dashboard
            </Link>
          </nav>
        </div>

        <div className="flex items-center gap-3 text-xs">
          <div
            className={`inline-flex items-center gap-2 px-2.5 py-1 rounded-full border font-medium ${
              offline
                ? "border-rose-500/40 bg-rose-950/50 text-rose-200"
                : health
                  ? "border-emerald-500/35 bg-emerald-950/40 text-emerald-200"
                  : "border-slate-700 bg-slate-900 text-slate-300"
            }`}
          >
            <Activity className="w-3.5 h-3.5" aria-hidden="true" />
            <span>
              {offline
                ? "mc-server offline"
                : health
                  ? `API ok · SQLite ${health.sqlite}`
                  : "Checking API…"}
            </span>
          </div>
        </div>
      </div>
    </header>
  );
}
