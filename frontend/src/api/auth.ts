import { apiClient } from "./apiUtils";
import { apiBaseURL } from "./config";
import type { APIResponse } from "./types";
import type { Session, User } from "@/types";

/** The caller's local-auth password, present when local auth is enabled. */
export interface LocalPasswordStatus {
  set: boolean;
  /** The config bootstrap admin, whose password startup resets from config. */
  managed_by_config: boolean;
}

export interface SessionResponse {
  user: User;
  session: Session;
  local_password?: LocalPasswordStatus;
}

export const authApi = {
  /**
   * Get current session information
   */
  getSession: () => apiClient.get<SessionResponse>("/me"),

  /**
   * Get login URL for OIDC authentication
   */
  getLoginUrl(redirectPath?: string): string {
    const loginUrl = `${apiBaseURL}/auth/login`;
    const params = redirectPath ? new URLSearchParams({ redirect: redirectPath }) : null;
    return params ? `${loginUrl}?${params}` : loginUrl;
  },

  /**
   * Local (email + password) login. Only available when the server has
   * [auth.local] enabled — see /api/v1/meta local_auth_enabled.
   */
  localLogin: (email: string, password: string) =>
    apiClient.post<{ user: User }>("/auth/local/login", { email, password }),

  /**
   * Change the caller's local password. Ends the caller's other sessions and
   * keeps this one.
   */
  changePassword: (currentPassword: string, newPassword: string) =>
    apiClient.put<{ message: string }>("/me/password", {
      current_password: currentPassword,
      new_password: newPassword,
    }),

  /**
   * Secure logout
   */
  async logout(): Promise<APIResponse<void>> {
    const response = await apiClient.post<void>("/auth/logout");
    sessionStorage.clear();
    localStorage.clear();
    return response;
  },
};
