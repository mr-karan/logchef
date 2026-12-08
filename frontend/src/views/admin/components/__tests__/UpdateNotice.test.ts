import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createApp, nextTick, type App } from "vue";
import { AxiosError, AxiosHeaders, type AxiosAdapter, type InternalAxiosRequestConfig } from "axios";
import { toast } from "vue-sonner";
import { i18n } from "@/i18n";
import { api, setForbiddenHandler } from "@/api/config";
import UpdateNotice from "../UpdateNotice.vue";

vi.mock("vue-sonner", () => ({
  toast: Object.assign(vi.fn(), { error: vi.fn(), success: vi.fn(), warning: vi.fn() }),
}));

const forbidden = vi.fn();
setForbiddenHandler(forbidden);

const requests: InternalAxiosRequestConfig[] = [];

function respond(status: number, data: unknown): AxiosAdapter {
  return async (config) => {
    requests.push(config);
    if (status === 200) {
      return { status, statusText: "OK", data, headers: {}, config };
    }
    throw new AxiosError("Request failed", "ERR_BAD_RESPONSE", config, null, {
      status,
      statusText: "",
      data,
      headers: {},
      config: { ...config, headers: new AxiosHeaders() },
    });
  };
}

const networkError: AxiosAdapter = async (config) => {
  requests.push(config);
  throw new AxiosError("Network Error", "ERR_NETWORK", config);
};

function status(available: string | null) {
  return {
    status: "success",
    data: {
      enabled: true,
      current_version: "v2.9.0",
      available_version: available,
      release_notes_url: available ? `https://github.com/mr-karan/logchef/releases/tag/${available}` : null,
      checked_at: "2026-12-07T00:00:00Z",
    },
  };
}

describe("UpdateNotice", () => {
  const originalAdapter = api.defaults.adapter;
  let app: App | undefined;
  let host: HTMLDivElement | undefined;

  beforeEach(() => {
    vi.clearAllMocks();
    requests.length = 0;
    vi.spyOn(console, "error").mockImplementation(() => {});
    localStorage.setItem("hadPreviousSession", "true");
  });

  afterEach(() => {
    app?.unmount();
    host?.remove();
    api.defaults.adapter = originalAdapter;
  });

  async function mount(adapter: AxiosAdapter) {
    api.defaults.adapter = adapter;
    host = document.createElement("div");
    document.body.appendChild(host);
    app = createApp(UpdateNotice);
    app.use(i18n).mount(host);
    await vi.waitFor(() => expect(requests).toHaveLength(1));
    await new Promise((resolve) => setTimeout(resolve, 0));
    await nextTick();
  }

  it("shows the available version and its release notes", async () => {
    await mount(respond(200, status("v2.9.1")));
    const notice = host!.querySelector('[data-testid="update-notice"]');
    expect(notice?.textContent).toContain("Logchef v2.9.1 is available");
    const link = notice?.querySelector("a");
    expect(link?.textContent).toContain("Release notes");
    expect(link?.getAttribute("href")).toBe("https://github.com/mr-karan/logchef/releases/tag/v2.9.1");
    expect(link?.getAttribute("target")).toBe("_blank");
    expect(link?.getAttribute("rel")).toBe("noopener noreferrer");
    expect(notice?.querySelector("button")).toBeNull();
    expect(requests[0].url).toBe("/admin/update-status");
    expect(requests[0].method).toBe("get");
  });

  it("shows nothing when no newer version is known", async () => {
    await mount(respond(200, status(null)));
    expect(host!.querySelector('[data-testid="update-notice"]')).toBeNull();
    expect(host!.textContent?.trim()).toBe("");
  });

  it.each([
    ["forbidden", respond(403, { status: "error", message: "Admin access required", error_type: "AuthorizationError" })],
    ["server error", respond(500, { status: "error", message: "boom", error_type: "GeneralError" })],
    ["network error", networkError],
  ])("shows nothing and raises no toast or redirect on a %s", async (_name, adapter) => {
    await mount(adapter);
    expect(host!.querySelector('[data-testid="update-notice"]')).toBeNull();
    expect(toast.error).not.toHaveBeenCalled();
    expect(toast).not.toHaveBeenCalled();
    expect(forbidden).not.toHaveBeenCalled();
  });
});
