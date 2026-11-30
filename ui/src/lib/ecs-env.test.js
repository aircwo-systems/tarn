import { describe, expect, test } from "bun:test";
import { parseEnv } from "node:util";
import { envCounts, envToDotenv, filterEnvEntries, secretLinkName, secretRefLabel } from "./ecs";

const entries = [
  { name: "API_TOKEN", source: "environment", value: "placeholder", shadowedBy: "secret" },
  { name: "API_TOKEN", source: "secret", valueFrom: "api", secretId: "api", secretName: "api", resolved: true },
  { name: "DB_PASSWORD", source: "secret", valueFrom: "arn:aws:secretsmanager:eu-west-2:000000000000:secret:db-AbC123:password::", secretId: "arn:aws:secretsmanager:eu-west-2:000000000000:secret:db-AbC123", jsonKey: "password", resolved: false, resolveError: "secret not found" },
  { name: "LOG_LEVEL", source: "environment", value: "info", shadowedBy: "override" },
  { name: "LOG_LEVEL", source: "override", value: "debug" },
  { name: "GREETING", source: "environment", value: "hello world" },
];

describe("ECS environment helpers", () => {
  test("counts effective variables, secrets, overrides and unresolved refs", () => {
    expect(envCounts(entries)).toEqual({ effective: 4, secrets: 2, overrides: 1, unresolved: 1 });
  });

  test("filters by name, value or secret reference", () => {
    expect(filterEnvEntries(entries, "debug").map((e) => e.source)).toEqual(["override"]);
    expect(filterEnvEntries(entries, "password").map((e) => e.name)).toEqual(["DB_PASSWORD"]);
    expect(filterEnvEntries(entries, "  ")).toBe(entries);
  });

  test("labels secret refs by secret name, falling back to the ARN", () => {
    expect(secretRefLabel(entries[1])).toBe("api");
    expect(secretRefLabel(entries[2])).toBe("db-AbC123 · password");
    expect(secretRefLabel({ secretId: "orders/redis" })).toBe("orders/redis");
    expect(secretRefLabel({ secretId: "arn:aws:ssm:us-east-1:000000000000:parameter/billing/dsn" })).toBe("dsn");
    expect(secretLinkName(entries[1])).toBe("api");
    expect(secretLinkName(entries[2])).toBeNull();
  });

  test("exports only effective variables as dotenv, secrets as comments until revealed", () => {
    expect(envToDotenv(entries)).toBe(
      ["# API_TOKEN ← secret api", `# DB_PASSWORD ← secret ${entries[2].valueFrom}`, "LOG_LEVEL=debug", "GREETING=hello world"].join("\n"),
    );
    expect(envToDotenv(entries, new Map([["API_TOKEN", "t0k"]]))).toContain("API_TOKEN=t0k");
  });

  test("preserves literal whitespace, quotes and backslashes in dotenv", () => {
    const values = ["", " \tword\\tword ", "one\ntwo", ' contains "double" and \'single\' quotes ', "a # b", " literal\\n ", "trailing\\"];
    const plain = values.map((value, i) => ({ name: `VAR_${i}`, source: "environment", value }));
    expect(parseEnv(envToDotenv(plain))).toEqual(Object.fromEntries(plain.map(({ name, value }) => [name, value])));
  });

  test("does not export inherited properties as revealed secrets", () => {
    expect(envToDotenv([{ name: "constructor", source: "secret", valueFrom: "demo" }])).toBe(
      "# constructor ← secret demo",
    );
  });

  test("reports values that Node dotenv cannot preserve", () => {
    expect(() => envToDotenv([{ name: "MULTILINE", source: "environment", value: "one\r\ntwo" }]))
      .toThrow("MULTILINE cannot be represented exactly");
  });
});
