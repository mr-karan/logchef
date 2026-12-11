import { describe, expect, it } from "vitest";
import { READ_ONLY_SCOPES, TOKEN_SCOPE_OPTIONS, TOKEN_SCOPE_PRESETS } from "./tokenScopes";

describe("tokenScopes", () => {
  const retired = new Set(["tokens:write", "users:write", "settings:write"]);

  it("excludes retired human-only write scopes from picker options and presets", () => {
    const optionValues = TOKEN_SCOPE_OPTIONS.map((option) => option.value as string);
    for (const scope of retired) {
      expect(optionValues).not.toContain(scope);
    }
    for (const preset of TOKEN_SCOPE_PRESETS) {
      for (const scope of preset.scopes) {
        expect(retired.has(scope)).toBe(false);
      }
    }
  });

  it("keeps read scopes for tokens, users, and settings available", () => {
    const optionValues = new Set(TOKEN_SCOPE_OPTIONS.map((option) => option.value));
    for (const scope of ["tokens:read", "users:read", "settings:read"] as const) {
      expect(optionValues.has(scope)).toBe(true);
      expect(READ_ONLY_SCOPES).toContain(scope);
    }
  });
});
