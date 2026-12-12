import type { KmsKeyReference, KmsKeySummary } from "#lib/types";
import type { Tone } from "#lib/components/rack/rc-tone-pill.svelte";

const REF_KINDS: Record<string, { label: string; param: string }> = {
  function: { label: "Lambda function", param: "fn" },
  secret: { label: "Secret", param: "name" },
  queue: { label: "SQS queue", param: "queue" },
  topic: { label: "SNS topic", param: "topic" },
  table: { label: "DynamoDB table", param: "table" },
  userpool: { label: "User pool", param: "pool" },
};

export const kmsKeyName = (key: Pick<KmsKeySummary, "aliases" | "id">) => key.aliases[0] ?? key.id;
export const kmsStateLabel = (state: string) => (state === "PendingDeletion" ? "Pending deletion" : state);
export const kmsStateTone = (state: string): Tone =>
  state === "Enabled" ? "green" : state === "Disabled" ? "amber" : state === "PendingDeletion" ? "red" : "neutral";
export const kmsManagerLabel = (manager: string) => (manager === "AWS" ? "AWS managed key" : "Customer managed key");
export const kmsOperationCount = ({ usage: u }: Pick<KmsKeySummary, "usage">) => u.encrypt + u.decrypt + u.dataKeys + u.reEncrypt;
export const kmsReferenceLabel = (ref: KmsKeyReference) => REF_KINDS[ref.kind]?.label ?? ref.kind;
export const kmsReferenceTarget = (ref: KmsKeyReference) => {
  const param = REF_KINDS[ref.kind]?.param;
  return param ? `${ref.tab}?${new URLSearchParams({ [param]: ref.id || ref.name })}` : ref.tab;
};
export const kmsKeyMatches = (key: KmsKeySummary, query: string) => {
  const q = query.trim().toLowerCase();
  return !q || [key.id, key.arn, key.description ?? "", ...key.aliases].some((v) => v.toLowerCase().includes(q));
};
export const kmsKeyIsNamed = (key: Pick<KmsKeySummary, "id" | "arn" | "aliases">, ref: string) =>
  ref === key.id || ref === key.arn || key.aliases.some((a) => ref === a || ref.endsWith(`:${a}`));
