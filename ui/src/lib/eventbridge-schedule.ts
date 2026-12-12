const UNIT_MS: Record<string, number> = { minute: 60_000, hour: 3_600_000, day: 86_400_000 };
const SVC_LABELS: Record<string, string> = { lambda: "Lambda", sqs: "SQS", sns: "SNS", states: "SFN", events: "Bus" };

export interface ScheduleInfo { kind: "rate" | "cron" | "pattern" | "invalid"; label: string; intervalMs?: number }

export const SCHEDULE_PRESETS = [
  { label: "1 min", expr: "rate(1 minute)" },
  { label: "5 min", expr: "rate(5 minutes)" },
  { label: "Hourly", expr: "rate(1 hour)" },
  { label: "Daily 09:00", expr: "cron(0 9 * * ? *)" },
  { label: "Weekdays", expr: "cron(0 9 ? * MON-FRI *)" },
];

export function describeSchedule(expr: string): ScheduleInfo {
  const value = expr.trim();
  if (!value) return { kind: "pattern", label: "Event pattern" };
  const rate = /^rate\(\s*(\d+)\s+(minutes?|hours?|days?)\s*\)$/i.exec(value);
  if (rate) {
    const n = Number(rate[1]), unit = rate[2].toLowerCase().replace(/s$/, "");
    return n < 1 ? { kind: "invalid", label: "Rate must be at least 1" } : { kind: "rate", label: n === 1 ? `Every ${unit}` : `Every ${n} ${unit}s`, intervalMs: n * UNIT_MS[unit] };
  }
  const cron = /^cron\((.+)\)$/i.exec(value);
  if (cron) {
    const fields = cron[1].trim().split(/\s+/);
    if (fields.length !== 6) return { kind: "invalid", label: "cron() needs 6 fields" };
    const [min, hour, dom, month, dow] = fields;
    const pad = (v: string) => v.padStart(2, "0");
    const plain = /^\d+$/.test(min) && /^\d+$/.test(hour);
    const at = plain ? ` at ${pad(hour)}:${pad(min)} UTC` : "";
    const daily = (dom === "*" || dom === "?") && (dow === "*" || dow === "?") && month === "*";
    const label =
      /^\d+$/.test(min) && hour === "*" && daily ? `Hourly at :${pad(min)}`
      : plain && daily ? `Daily${at}`
      : plain && (dom === "?" || dom === "*") && dow !== "*" && dow !== "?" ? `${dow}${at}`
      : plain && /^\d+$/.test(dom) && month === "*" ? `Monthly on day ${dom}${at}`
      : "Custom cron";
    return { kind: "cron", label };
  }
  return { kind: "invalid", label: "Use rate(…) or cron(…)" };
}

export function functionNameFromArn(arn: string): string | null {
  const idx = arn.indexOf(":function:");
  return idx < 0 ? null : arn.slice(idx + 10).split(":")[0] || null;
}

export function targetService(arn: string): string {
  const svc = arn.split(":")[2];
  return SVC_LABELS[svc] ?? (svc ? svc.toUpperCase() : "ARN");
}
