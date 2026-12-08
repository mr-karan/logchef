// @vitest-environment node
import { describe, expect, it } from "vitest";
import { localPasswordProblem } from "../localPassword";

describe("localPasswordProblem", () => {
  it("accepts a matching password within the limits", () => {
    expect(localPasswordProblem("0123456789", "0123456789")).toBeNull();
    expect(localPasswordProblem("a".repeat(72), "a".repeat(72))).toBeNull();
  });

  it("counts characters for the minimum, as the server does", () => {
    expect(localPasswordProblem("012345678", "012345678")).toBe("tooShort");
    expect(localPasswordProblem("密".repeat(9), "密".repeat(9))).toBe("tooShort");
    expect(localPasswordProblem("密".repeat(10), "密".repeat(10))).toBeNull();
  });

  it("counts bytes for the maximum, as bcrypt does", () => {
    expect(localPasswordProblem("a".repeat(73), "a".repeat(73))).toBe("tooLong");
    expect(localPasswordProblem("密".repeat(25), "密".repeat(25))).toBe("tooLong");
  });

  it("reports a mismatched confirmation last", () => {
    expect(localPasswordProblem("0123456789", "0123456780")).toBe("mismatch");
    expect(localPasswordProblem("short", "other")).toBe("tooShort");
  });
});
