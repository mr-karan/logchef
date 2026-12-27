import { describe, expect, it } from "vitest";
import { READ_ONLY_SCOPES, TOKEN_SCOPE_OPTIONS } from "./tokenScopes";

describe("tokenScopes", () => {
  it("keeps read scopes for tokens, users, and settings available", () => {
    const optionValues = new Set(TOKEN_SCOPE_OPTIONS.map((option) => option.value));
    for (const scope of ["tokens:read", "users:read", "settings:read"] as const) {
      expect(optionValues.has(scope)).toBe(true);
      expect(READ_ONLY_SCOPES).toContain(scope);
    }
  });
});
