// Client-side mirror of the server's local-auth password rules
// (internal/auth/local.go). The server checks again; this only gives the
// message before a round trip.
export const MIN_LOCAL_PASSWORD_LENGTH = 10;
export const MAX_LOCAL_PASSWORD_BYTES = 72;

export type LocalPasswordProblem = "tooShort" | "tooLong" | "mismatch";

/** Returns the first problem with a new password and its confirmation, or null. */
export function localPasswordProblem(password: string, confirmation: string): LocalPasswordProblem | null {
  if ([...password].length < MIN_LOCAL_PASSWORD_LENGTH) return "tooShort";
  if (new TextEncoder().encode(password).length > MAX_LOCAL_PASSWORD_BYTES) return "tooLong";
  if (password !== confirmation) return "mismatch";
  return null;
}
