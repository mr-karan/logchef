import { apiClient } from "./apiUtils";

export type DestinationType = "email" | "webhook" | "slack" | "pagerduty" | "alertmanager";
export type AlertmanagerAuth = "" | "bearer" | "basic";
export type DestinationScope = "private" | "team" | "global";

export interface DestinationConfig {
  user_ids?: number[];
  addresses?: string[];
  payload_version?: number;
  urls?: string[];
  labels?: Record<string, string>;
  auth?: AlertmanagerAuth;
}

export interface NotificationDestination {
  id: number;
  name: string;
  type: DestinationType;
  scope: DestinationScope;
  team_id?: number;
  config: DestinationConfig;
  has_secret: boolean;
  secret_hint?: string;
  is_active: boolean;
  created_by?: number;
  created_at: string;
  updated_at: string;
  // The latest delivery. A sent one may carry an error: an Alertmanager destination
  // names the URLs that refused an alert another accepted.
  last_delivery?: DestinationDelivery;
}

export interface DestinationDelivery {
  at: string;
  status: "sent" | "failed" | "unknown";
  error?: string;
}

// A blank secret on update keeps the stored one.
export interface DestinationRequest {
  name: string;
  type: DestinationType;
  scope: DestinationScope;
  team_id?: number;
  config: DestinationConfig;
  secret: string;
  is_active?: boolean;
}

// A saved destination is tested by id with its stored secret: a webhook may try another payload
// version, and an Alertmanager destination its edited URLs, labels and auth, before they are saved.
export type DestinationTestRequest =
  | { id: number; config?: Pick<DestinationConfig, "payload_version" | "urls" | "labels" | "auth"> }
  | DestinationRequest;

export interface DestinationTestResult {
  target: string;
  ok: boolean;
  error?: string;
}

export interface DestinationTestResponse {
  ok: boolean;
  results: DestinationTestResult[];
}

export const notificationDestinationsApi = {
  list: () => apiClient.get<NotificationDestination[]>("/notification-destinations"),
  create: (payload: DestinationRequest) =>
    apiClient.post<NotificationDestination>("/notification-destinations", payload),
  update: (id: number, payload: DestinationRequest) =>
    apiClient.put<NotificationDestination>(`/notification-destinations/${id}`, payload),
  delete: (id: number) =>
    apiClient.delete<{ message: string }>(`/notification-destinations/${id}`),
  test: (payload: DestinationTestRequest) =>
    apiClient.post<DestinationTestResponse>("/notification-destinations/test", payload),
};
