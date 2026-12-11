import { apiClient } from "./apiUtils";
import type { TokenScope } from "@/lib/tokenScopes";

export type OAuthClientKind = "native" | "web" | "dynamic" | "unknown";
export type OAuthClientClassification =
  | "builtin_cli"
  | "builtin_mcp"
  | "admin_configured"
  | "dynamic"
  | "unknown";
export type OAuthResourceKind = "api" | "mcp" | "unknown";

export interface OAuthClientInfo {
  id: string;
  name: string;
  kind: OAuthClientKind;
  classification?: OAuthClientClassification;
}

export interface OAuthScopeInfo {
  scope: TokenScope;
  description: string;
}

export interface OAuthConsentRequest {
  id: string;
  client: OAuthClientInfo;
  instance: string;
  resource: string;
  resource_kind: OAuthResourceKind;
  scopes: OAuthScopeInfo[];
  write_scopes?: OAuthScopeInfo[];
  write_grant_ttl_seconds?: number;
  offline_access: boolean;
  redirect_uri: string;
  redirect_origin?: string;
  user: { id: number; email: string; full_name: string };
  expires_at: string;
}

export interface ConnectedApp {
  id: number;
  client: OAuthClientInfo;
  resource: string;
  resource_kind: OAuthResourceKind;
  scopes: TokenScope[];
  write_scopes?: TokenScope[];
  write_expires_at?: string | null;
  offline_access: boolean;
  created_at: string;
  last_used_at: string | null;
}

// Consent and Connected apps are session-only. The browser sends Origin on
// POST and DELETE, which the server checks against its public URL.
export const oauthApi = {
  getRequest: (id: string) =>
    apiClient.get<OAuthConsentRequest>(`/oauth/requests/${encodeURIComponent(id)}`, { suppressErrorToast: true }),
  decide: (id: string, approve: boolean, approvedWriteScopes: TokenScope[] = []) =>
    apiClient.post<{ redirect_url: string }>(
      `/oauth/requests/${encodeURIComponent(id)}/decision`,
      approve ? { approve, approved_write_scopes: approvedWriteScopes } : { approve },
      { suppressErrorToast: true },
    ),
  listConnectedApps: () => apiClient.get<ConnectedApp[]>("/me/connected-apps"),
  revokeConnectedApp: (id: number) => apiClient.delete<null>(`/me/connected-apps/${id}`),
  revokeConnectedAppWrites: (id: number) => apiClient.delete<null>(`/me/connected-apps/${id}/writes`),
};
