import type { Tone } from "#lib/components/rack/rc-tone-pill.svelte";
import type { CognitoUser, CognitoUserStatus } from "#lib/types";

export const displayName = (u: Pick<CognitoUser, "username" | "sub" | "email" | "phone">) =>
  u.username === u.sub ? u.email || u.phone || u.username : u.username;

const TONES: Partial<Record<CognitoUserStatus, Tone>> = {
  CONFIRMED: "green", UNCONFIRMED: "amber", FORCE_CHANGE_PASSWORD: "amber", RESET_REQUIRED: "red",
};
export const statusTone = (status: CognitoUserStatus): Tone => TONES[status] ?? "neutral";
export const statusLabel = (status: CognitoUserStatus) => status.toLowerCase().replaceAll("_", " ");

export function purposeLabel(purpose: string, attribute?: string): string {
  if (purpose === "signup") return "Sign-up confirmation";
  if (purpose === "reset") return "Password reset";
  if (purpose === "invite") return "Temporary password";
  if (purpose === "mfa") return attribute === "email" ? "Email MFA" : "SMS MFA";
  if (purpose.startsWith("verify:")) return purpose.slice(7) === "phone_number" ? "Verify phone" : "Verify email";
  return purpose;
}

export function expiresIn(value: string, now = Date.now()): string {
  const diff = new Date(value).getTime() - now;
  if (Number.isNaN(diff)) return "--";
  if (diff <= 0) return "expired";
  if (diff < 60_000) return `in ${Math.ceil(diff / 1000)}s`;
  if (diff < 3_600_000) return `in ${Math.round(diff / 60_000)}m`;
  if (diff < 86_400_000) return `in ${Math.round(diff / 3_600_000)}h`;
  return `in ${Math.round(diff / 86_400_000)}d`;
}

export const functionName = (arn: string) => {
  const i = arn.indexOf(":function:");
  return i < 0 ? arn : arn.slice(i + 10).split(":")[0];
};
