import { api } from "./config";
import type { APIResponse } from "./types";
import type { AxiosResponse } from "axios";

/**
 * Generic API request function to reduce repetitive code
 */
async function apiRequest<T>(
  method: "get" | "post" | "put" | "patch" | "delete",
  url: string,
  data?: unknown,
  options?: RequestOptions
): Promise<APIResponse<T>> {
  const config = {
    ...(options?.timeout ? { timeout: options.timeout * 1000 } : {}), // Convert seconds to milliseconds
    ...(options?.signal ? { signal: options.signal } : {}),
    // Custom flag read back off `error.config` by the response interceptor to
    // suppress the global error toast (e.g. per-panel 403s on a dashboard, where
    // an inline locked/error state is shown instead of a toast storm).
    ...(options?.suppressErrorToast ? { suppressErrorToast: true } : {}),
    ...(options?.suppressForbiddenRedirect ? { suppressForbiddenRedirect: true } : {}),
    // Per-request headers, such as the dashboard client contract headers.
    ...(options?.headers ? { headers: options.headers } : {}),
  };
  
  let response;
  if (method === "get" || method === "delete") {
    response = await api[method]<APIResponse<T>>(url, config);
  } else {
    // post, put, patch all send data in body
    response = await api[method]<APIResponse<T>>(url, data, config);
  }
  options?.onHeaders?.(response.headers);
  return response.data;
}

/**
 * Shorthand methods for common API operations
 */
export type RequestOptions = {
  timeout?: number;
  signal?: AbortSignal;
  suppressErrorToast?: boolean;
  suppressForbiddenRedirect?: boolean;
  headers?: Record<string, string>;
  onHeaders?: (headers: AxiosResponse["headers"]) => void;
};

export const apiClient = {
  get: <T>(url: string, options?: RequestOptions) => apiRequest<T>("get", url, undefined, options),
  post: <T>(url: string, data?: unknown, options?: RequestOptions) => apiRequest<T>("post", url, data, options),
  put: <T>(url: string, data?: unknown, options?: RequestOptions) => apiRequest<T>("put", url, data, options),
  patch: <T>(url: string, data?: unknown, options?: RequestOptions) => apiRequest<T>("patch", url, data, options),
  delete: <T>(url: string, options?: RequestOptions) => apiRequest<T>("delete", url, undefined, options)
};
