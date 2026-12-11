import { afterEach, describe, expect, it, vi } from "vitest";
import { createApp, nextTick, type App } from "vue";
import { createPinia } from "pinia";
import { i18n } from "@/i18n";
import type { ConnectedApp } from "@/api/oauth";

const listMock = vi.fn();
const revokeMock = vi.fn();
const revokeWritesMock = vi.fn();

vi.mock("@/api/oauth", () => ({
  oauthApi: {
    listConnectedApps: (...args: unknown[]) => listMock(...args),
    revokeConnectedApp: (...args: unknown[]) => revokeMock(...args),
    revokeConnectedAppWrites: (...args: unknown[]) => revokeWritesMock(...args),
  },
}));

vi.mock("@/composables/useToast", () => ({
  useToast: () => ({ toast: vi.fn() }),
}));

const { default: ConnectedApps } = await import("../ConnectedApps.vue");

let app: App | null = null;
let host: HTMLDivElement | null = null;

async function flush() {
  for (let i = 0; i < 6; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    await nextTick();
  }
}

afterEach(() => {
  app?.unmount();
  app = null;
  host?.remove();
  host = null;
  listMock.mockReset();
  revokeMock.mockReset();
  revokeWritesMock.mockReset();
  document.body.innerHTML = "";
});

describe("ConnectedApps", () => {
  it("shows active write areas with expiry and revokes write access without revoking reads", async () => {
    const withWrites: ConnectedApp = {
      id: 42,
      client: { id: "logchef-cli", name: "Logchef CLI", kind: "native", classification: "builtin_cli" },
      resource: "http://127.0.0.1:8125/api",
      resource_kind: "api",
      scopes: ["alerts:read", "logs:read"],
      write_scopes: ["alerts:write"],
      write_expires_at: "2026-12-12T10:00:00Z",
      offline_access: true,
      created_at: "2026-12-11T10:00:00Z",
      last_used_at: null,
    };
    const readOnly: ConnectedApp = {
      ...withWrites,
      write_scopes: [],
      write_expires_at: null,
    };

    listMock
      .mockResolvedValueOnce({ status: "success", data: [withWrites] })
      .mockResolvedValueOnce({ status: "success", data: [readOnly] });
    revokeWritesMock.mockResolvedValue({ status: "success", data: null });

    host = document.createElement("div");
    document.body.appendChild(host);
    app = createApp(ConnectedApps);
    app.use(createPinia()).use(i18n).mount(host);
    await flush();

    expect(host.querySelector('[data-testid="connected-app-write-scopes"]')?.textContent).toContain("alerts:write");
    expect(host.querySelector('[data-testid="connected-app-write-expiry"]')?.textContent).toContain("Expires");

    const revokeWritesBtn = host.querySelector<HTMLButtonElement>('[data-testid="revoke-write-access"]');
    expect(revokeWritesBtn).not.toBeNull();
    revokeWritesBtn!.click();
    await flush();

    // Confirm inside the dialog (teleported into document.body).
    const confirmBtn = [...document.body.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === "Revoke write access" && b !== revokeWritesBtn,
    );
    expect(confirmBtn).toBeDefined();
    confirmBtn!.click();
    await flush();

    expect(revokeWritesMock).toHaveBeenCalledWith(42);
    expect(revokeMock).not.toHaveBeenCalled();
    expect(host.querySelector('[data-testid="connected-app-write-scopes"]')).toBeNull();
    expect(host.textContent).toContain("alerts:read");
  });
});
