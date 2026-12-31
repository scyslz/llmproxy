import React from "react";
import { Info } from "lucide-react";

export function InfoTip({ text }: { text: string }) {
  return (
    <span
      className="group/tip relative inline-flex shrink-0 cursor-help items-center outline-none"
      tabIndex={0}
      aria-label={text}
    >
      <Info className="h-3.5 w-3.5 text-neutral-400 transition-colors group-hover/tip:text-neutral-700 group-focus/tip:text-neutral-700" />
      <span className="pointer-events-none absolute left-0 top-full z-30 mt-1.5 hidden w-max max-w-[260px] whitespace-pre-line rounded-lg bg-neutral-900 px-2.5 py-1.5 text-[10px] font-medium leading-relaxed text-white shadow-lg group-hover/tip:block group-focus/tip:block">
        {text}
      </span>
    </span>
  );
}

export function SettingCard({
  icon,
  title,
  tip,
  action,
  children
}: {
  icon: React.ReactNode;
  title: string;
  tip?: string;
  action?: React.ReactNode;
  children?: React.ReactNode;
}) {
  return (
    <section className="rounded-2xl border border-neutral-200 bg-white shadow-xs">
      <div className={`flex items-center justify-between gap-3 px-4 pt-4 sm:px-5 ${children ? "pb-3" : "pb-4"}`}>
        <div className="flex min-w-0 items-center gap-2.5">
          <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-neutral-200 bg-neutral-100 text-neutral-700">
            {icon}
          </div>
          <h3 className="font-display text-sm font-semibold leading-tight text-neutral-800">{title}</h3>
          {tip && <InfoTip text={tip} />}
        </div>
        {action && <div className="shrink-0">{action}</div>}
      </div>
      {children && <div className="space-y-3 px-4 pb-4 sm:px-5 sm:pb-5">{children}</div>}
    </section>
  );
}

export function Toggle({
  checked,
  onChange,
  disabled
}: {
  checked: boolean;
  onChange: (value: boolean) => void;
  disabled?: boolean;
}) {
  return (
    <label className={`relative inline-flex select-none items-center ${disabled ? "cursor-not-allowed opacity-40" : "cursor-pointer"}`}>
      <input
        type="checkbox"
        className="peer sr-only"
        checked={checked}
        disabled={disabled}
        onChange={(e) => onChange(e.target.checked)}
      />
      <div className="h-6 w-11 rounded-full bg-neutral-200 after:absolute after:left-[2px] after:top-[2px] after:h-5 after:w-5 after:rounded-full after:border after:border-neutral-300 after:bg-white after:content-[''] after:transition-all peer-checked:bg-neutral-900 peer-checked:after:translate-x-full peer-checked:after:border-white peer-focus-visible:ring-2 peer-focus-visible:ring-neutral-300"></div>
    </label>
  );
}
