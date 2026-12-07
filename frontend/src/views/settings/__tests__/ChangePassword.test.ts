import { afterEach, describe, expect, it, vi } from "vitest";
import { createApp, nextTick } from "vue";
import { createPinia } from "pinia";
import { i18n } from "@/i18n";
import type { LocalPasswordStatus } from "@/api/auth";

const server = {
  status: undefined as LocalPasswordStatus | undefined,
  changes: [] as Array<[string, string]>,
  sessionFailures: 0,
  changeFails: false,
};

vi.mock("@/api/auth", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/api/auth")>()),
  authApi: {
    getSession: () => {
      if (server.sessionFailures > 0) {
        server.sessionFailures--;
        return Promise.reject({ status: "error", message: "network down", error_type: "NetworkError" });
      }
      return Promise.resolve({ status: "success", data: { user: {}, session: {}, local_password: server.status } });
    },
    changePassword: (current: string, next: string) => {
      server.changes.push([current, next]);
      return Promise.resolve(server.changeFails
        ? { status: "error", message: "Current password is incorrect", error_type: "ValidationError" }
        : { status: "success", data: { message: "ok" } });
    },
  },
}));

const { default: ChangePassword } = await import("../ChangePassword.vue");

let host: HTMLElement | null = null;
let unmount: (() => void) | null = null;

async function flush() {
  for (let i = 0; i < 5; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    await nextTick();
  }
}

async function mount(status: LocalPasswordStatus | undefined) {
  server.status = status;
  host = document.createElement("div");
  document.body.appendChild(host);
  const app = createApp(ChangePassword);
  app.use(createPinia());
  app.use(i18n);
  app.mount(host);
  unmount = () => app.unmount();
  await flush();
}

function fill(id: string, value: string) {
  const input = host?.querySelector<HTMLInputElement>(`#${id}`);
  if (!input) throw new Error(`input ${id} not found`);
  input.value = value;
  input.dispatchEvent(new Event("input"));
}

async function submit() {
  await flush();
  host?.querySelector("[data-testid=change-password-form]")?.dispatchEvent(new Event("submit", { cancelable: true }));
  await flush();
}

const problem = () => host?.querySelector("[data-testid=password-problem]")?.textContent ?? "";

afterEach(() => {
  unmount?.();
  unmount = null;
  host?.remove();
  host = null;
  server.changes = [];
  server.sessionFailures = 0;
  server.changeFails = false;
});

describe("ChangePassword", () => {
  it("changes the password and clears the form", async () => {
    await mount({ set: true, managed_by_config: false });
    fill("current-password", "old-password-1");
    fill("new-password", "new-password-22");
    fill("confirm-new-password", "new-password-22");
    await submit();

    expect(server.changes).toEqual([["old-password-1", "new-password-22"]]);
    expect(host?.querySelector<HTMLInputElement>("#current-password")?.value).toBe("");
  });

  it("checks the new password before sending it", async () => {
    await mount({ set: true, managed_by_config: false });
    fill("current-password", "old-password-1");
    fill("new-password", "old-password-1");
    fill("confirm-new-password", "old-password-1");
    await submit();
    expect(problem()).toContain("different from your current one");

    fill("new-password", "new-password-22");
    fill("confirm-new-password", "new-password-23");
    await submit();
    expect(problem()).toContain("do not match");

    expect(server.changes).toEqual([]);
  });

  it("explains why there is no form", async () => {
    await mount({ set: true, managed_by_config: true });
    expect(host?.querySelector("[data-testid=password-managed-by-config]")?.textContent).toContain("auth.local.admin_password");
    expect(host?.querySelector("[data-testid=change-password-form]")).toBeNull();
    unmount?.();
    host?.remove();

    await mount({ set: false, managed_by_config: false });
    expect(host?.querySelector("[data-testid=password-not-set]")?.textContent).toContain("single sign-on");
    expect(host?.querySelector("[data-testid=change-password-form]")).toBeNull();
    unmount?.();
    host?.remove();

    await mount(undefined);
    expect(host?.querySelector("[data-testid=password-unavailable]")).not.toBeNull();
    expect(host?.querySelector("[data-testid=change-password-form]")).toBeNull();
  });

  it("clears the passwords after a failed change", async () => {
    server.changeFails = true;
    await mount({ set: true, managed_by_config: false });
    fill("current-password", "wrong-password-1");
    fill("new-password", "new-password-22");
    fill("confirm-new-password", "new-password-22");
    await submit();
    expect(server.changes).toEqual([["wrong-password-1", "new-password-22"]]);
    for (const id of ["current-password", "new-password", "confirm-new-password"]) {
      expect(host?.querySelector<HTMLInputElement>(`#${id}`)?.value, id).toBe("");
    }
  });

  it("says a failed load failed and retries it", async () => {
    server.sessionFailures = 1;
    await mount({ set: true, managed_by_config: false });
    expect(host?.querySelector("[data-testid=password-load-failed]")).not.toBeNull();
    expect(host?.querySelector("[data-testid=password-unavailable]")).toBeNull();
    host?.querySelector<HTMLElement>("[data-testid=password-load-retry]")?.click();
    await flush();
    expect(host?.querySelector("[data-testid=change-password-form]")).not.toBeNull();
  });
});
