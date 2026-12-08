import { afterEach, describe, expect, it, vi } from "vitest";
import { createApp, nextTick } from "vue";
import { createPinia } from "pinia";
import { i18n } from "@/i18n";

const server = {
  createdEmails: [] as string[],
  payloads: [] as Array<Record<string, unknown>>,
  actionArgs: [] as string[],
  release: null as (() => void) | null,
};

vi.mock("@/api/users", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/api/users")>()),
  usersApi: {
    createUser: (payload: { email: string }) => {
      server.createdEmails.push(payload.email);
      server.payloads.push(payload);
      if (payload.email === "slow@example.com") {
        return new Promise((resolve) => { server.release = () => resolve({ status: "success", data: { id: "2", ...payload } }); });
      }
      if (payload.email === "taken@example.com") {
        return Promise.resolve({ status: "error", message: "user already exists", error_type: "ConflictError" });
      }
      return Promise.resolve({ status: "success", data: { id: "1", ...payload } });
    },
    listUsers: () => Promise.reject({ status: "error", message: "list failed", error_type: "DatabaseError" }),
  },
}));

const { metaApi } = await import("@/api/meta");
const { useMetaStore } = await import("@/stores/meta");
const { default: AddUser } = await import("../AddUser.vue");

let host: HTMLElement | null = null;
let unmount: (() => void) | null = null;

async function flush() {
  for (let i = 0; i < 5; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    await nextTick();
  }
}

function dialog(): HTMLElement | null {
  return document.body.querySelector<HTMLElement>("[role=dialog]");
}

function fill(id: string, value: string) {
  const input = dialog()?.querySelector<HTMLInputElement>(`#${id}`);
  if (!input) throw new Error(`input ${id} not found`);
  input.value = value;
  input.dispatchEvent(new Event("input"));
}

afterEach(() => {
  unmount?.();
  unmount = null;
  host?.remove();
  host = null;
  server.createdEmails = [];
  server.payloads = [];
  server.actionArgs = [];
  server.release?.();
  server.release = null;
  vi.restoreAllMocks();
});

async function mountAddUser(localAuthEnabled: boolean) {
  vi.spyOn(console, "error").mockImplementation(() => {});
  vi.spyOn(metaApi, "getMeta").mockResolvedValue({
    status: "success",
    data: { version: "test", http_server_timeout: "5s", max_query_limit: 100, local_auth_enabled: localAuthEnabled },
  } as Awaited<ReturnType<typeof metaApi.getMeta>>);
  host = document.createElement("div");
  document.body.appendChild(host);
  const app = createApp(AddUser);
  const pinia = createPinia();
  // Record every store action's arguments, as Vue devtools would show them.
  pinia.use(({ store }) => {
    store.$onAction(({ name, args }) => { server.actionArgs.push(`${store.$id}.${name} ${JSON.stringify(args)}`); });
  });
  app.use(pinia);
  app.use(i18n);
  await useMetaStore(pinia).loadMeta();
  app.mount(host);
  unmount = () => app.unmount();
  host.querySelector("button")?.click();
  await flush();
  fill("full_name", "Customer A");
  fill("email", "user@example.com");
}

async function submit() {
  await flush();
  dialog()?.querySelector("form")?.dispatchEvent(new Event("submit", { cancelable: true }));
  await flush();
}

describe("AddUser", () => {
  it("closes the dialog when the user is created even if the list refresh fails", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    host = document.createElement("div");
    document.body.appendChild(host);
    const app = createApp(AddUser);
    app.use(createPinia());
    app.use(i18n);
    app.mount(host);
    unmount = () => app.unmount();

    host.querySelector("button")?.click();
    await flush();
    fill("full_name", "Customer A");
    fill("email", "user@example.com");
    await flush();
    dialog()?.querySelector("form")?.dispatchEvent(new Event("submit", { cancelable: true }));
    await flush();

    expect(server.createdEmails).toEqual(["user@example.com"]);
    expect(dialog()).toBeNull();
  });

  it("sends an optional password when local auth is on", async () => {
    await mountAddUser(true);
    fill("password", "first-password-1");
    fill("password_confirm", "first-password-1");
    await submit();
    expect(server.payloads).toEqual([expect.objectContaining({ email: "user@example.com", password: "first-password-1" })]);
  });

  it("creates the user without a password when the fields stay empty", async () => {
    await mountAddUser(true);
    await submit();
    expect(server.payloads).toHaveLength(1);
    expect(server.payloads[0]).not.toHaveProperty("password");
  });

  it("does not create the user when the passwords differ", async () => {
    await mountAddUser(true);
    fill("password", "first-password-1");
    fill("password_confirm", "first-password-2");
    await submit();
    expect(server.payloads).toEqual([]);
    expect(dialog()?.querySelector("[data-testid=password-problem]")?.textContent).toContain("do not match");
  });

  it("hides the password fields when local auth is off", async () => {
    await mountAddUser(false);
    expect(dialog()?.querySelector("#password")).toBeNull();
  });

  it("never passes the password to a store action", async () => {
    await mountAddUser(true);
    fill("password", "first-password-1");
    fill("password_confirm", "first-password-1");
    await submit();
    expect(server.payloads).toHaveLength(1);
    expect(server.actionArgs.length).toBeGreaterThan(0);
    expect(server.actionArgs.join("\n")).not.toContain("first-password-1");
  });

  it("shows empty password fields after cancel and reopen", async () => {
    await mountAddUser(true);
    fill("password", "typed-then-cancelled");
    fill("password_confirm", "typed-then-cancelled");
    await flush();
    dialog()?.querySelector<HTMLElement>("[data-slot=dialog-close]")?.click();
    await flush();
    expect(dialog()).toBeNull();
    host?.querySelector("button")?.click();
    await flush();
    expect(dialog()?.querySelector<HTMLInputElement>("#password")?.value).toBe("");
    expect(dialog()?.querySelector<HTMLInputElement>("#password_confirm")?.value).toBe("");
    expect(server.payloads).toEqual([]);
  });

  it("clears the password after a failed create", async () => {
    await mountAddUser(true);
    fill("email", "taken@example.com");
    fill("password", "first-password-1");
    fill("password_confirm", "first-password-1");
    await submit();
    expect(server.payloads).toHaveLength(1);
    expect(dialog()).not.toBeNull();
    expect(dialog()?.querySelector<HTMLInputElement>("#password")?.value).toBe("");
    expect(dialog()?.querySelector<HTMLInputElement>("#password_confirm")?.value).toBe("");
    // Other fields stay, so fixing the email does not mean retyping them.
    expect(dialog()?.querySelector<HTMLInputElement>("#email")?.value).toBe("taken@example.com");
  });

  async function chooseStatus(label: string) {
    const trigger = [...(dialog()?.querySelectorAll<HTMLElement>("[role=combobox]") ?? [])].find((el) => el.textContent?.includes("Active"));
    if (!trigger) throw new Error("no status select");
    trigger.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
    await vi.waitFor(() => expect(document.querySelector("[role=option]")).not.toBeNull());
    const option = [...document.querySelectorAll<HTMLElement>("[role=option]")].find((el) => el.textContent?.trim() === label);
    if (!option) throw new Error(`no option ${label}`);
    option.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    await flush();
  }

  it("sends the chosen status with a password", async () => {
    await mountAddUser(true);
    await chooseStatus("Inactive");
    fill("password", "first-password-1");
    fill("password_confirm", "first-password-1");
    await submit();
    expect(server.payloads).toEqual([expect.objectContaining({ status: "inactive", password: "first-password-1" })]);
  });

  it("sends the chosen status without a password", async () => {
    await mountAddUser(true);
    await chooseStatus("Inactive");
    await submit();
    expect(server.payloads).toHaveLength(1);
    expect(server.payloads[0]).toMatchObject({ status: "inactive" });
    expect(server.payloads[0]).not.toHaveProperty("password");
  });

  it("disables the form while a create with a password is in flight", async () => {
    await mountAddUser(true);
    fill("email", "slow@example.com");
    fill("password", "first-password-1");
    fill("password_confirm", "first-password-1");
    await submit();
    expect(server.payloads).toHaveLength(1);
    for (const id of ["full_name", "email", "password", "password_confirm"]) {
      expect(dialog()?.querySelector<HTMLInputElement>(`#${id}`)?.disabled, id).toBe(true);
    }
    const combos = [...(dialog()?.querySelectorAll<HTMLElement>("[role=combobox]") ?? [])];
    expect(combos.length).toBe(2);
    for (const combo of combos) expect(combo.hasAttribute("disabled") || combo.getAttribute("data-disabled") !== null).toBe(true);
    server.release?.();
    server.release = null;
    await flush();
    expect(dialog()).toBeNull();
  });
});
