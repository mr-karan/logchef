import { afterEach, describe, expect, it, vi } from "vitest";
import { createApp, h, nextTick, ref } from "vue";
import { createPinia } from "pinia";
import { i18n } from "@/i18n";
import type { User } from "@/types";

const server = { calls: [] as Array<{ id: string; password: string }>, fail: false };

vi.mock("@/api/users", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/api/users")>()),
  usersApi: {
    setUserPassword: (id: string, password: string) => {
      server.calls.push({ id, password });
      return Promise.resolve(server.fail
        ? { status: "error", message: "Audit log unavailable", error_type: "GeneralError" }
        : { status: "success", data: { message: "ok" } });
    },
  },
}));

const { default: SetUserPasswordDialog } = await import("../SetUserPasswordDialog.vue");

const user = { id: 7, email: "member@example.com", full_name: "Member Seven" } as unknown as User;

let host: HTMLElement | null = null;
let unmount: (() => void) | null = null;
const closes: boolean[] = [];

async function flush() {
  for (let i = 0; i < 5; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    await nextTick();
  }
}

// The dialog is mounted under a parent that owns `open`, as UsersList does.
const open = ref(true);

function mount() {
  open.value = true;
  host = document.createElement("div");
  document.body.appendChild(host);
  const app = createApp({
    render: () => h(SetUserPasswordDialog, {
      open: open.value,
      user,
      "onUpdate:open": (v: boolean) => { closes.push(v); open.value = v; },
    }),
  });
  app.use(createPinia());
  app.use(i18n);
  app.mount(host);
  unmount = () => app.unmount();
}

function value(id: string) {
  return document.body.querySelector<HTMLInputElement>(`#${id}`)?.value;
}

async function confirmSave() {
  const confirm = confirmDialog();
  const button = [...(confirm?.querySelectorAll("button") ?? [])].find((b) => b.textContent?.trim() === "Set password");
  button?.click();
  await flush();
}

function fill(id: string, value: string) {
  const input = document.body.querySelector<HTMLInputElement>(`#${id}`);
  if (!input) throw new Error(`input ${id} not found`);
  input.value = value;
  input.dispatchEvent(new Event("input"));
}

async function submit() {
  await flush();
  document.body.querySelector("[data-testid=set-password-dialog] form")?.dispatchEvent(new Event("submit", { cancelable: true }));
  await flush();
}

function confirmDialog(): HTMLElement | null {
  return document.body.querySelector<HTMLElement>("[role=alertdialog]");
}

afterEach(() => {
  unmount?.();
  unmount = null;
  host?.remove();
  host = null;
  server.calls = [];
  server.fail = false;
  closes.length = 0;
});

describe("SetUserPasswordDialog", () => {
  it("asks for confirmation, then sets the password and closes", async () => {
    mount();
    await flush();
    fill("set-password", "a-new-password");
    fill("set-password-confirm", "a-new-password");
    await submit();

    await vi.waitFor(() => expect(confirmDialog()).not.toBeNull(), { timeout: 2000 });
    expect(server.calls).toEqual([]);
    const confirm = confirmDialog();
    expect(confirm?.textContent).toContain("Member Seven is signed out everywhere");
    const button = [...(confirm?.querySelectorAll("button") ?? [])].find((b) => b.textContent?.trim() === "Set password");
    button?.click();
    await flush();

    expect(server.calls).toEqual([{ id: "7", password: "a-new-password" }]);
    expect(closes).toContain(false);
  });

  it("does not ask to confirm a password that breaks the rules", async () => {
    mount();
    await flush();
    fill("set-password", "short");
    fill("set-password-confirm", "short");
    await submit();
    expect(document.body.querySelector("[data-testid=password-problem]")?.textContent).toContain("at least 10 characters");

    fill("set-password", "long-enough-1");
    fill("set-password-confirm", "long-enough-2");
    await submit();
    expect(document.body.querySelector("[data-testid=password-problem]")?.textContent).toContain("do not match");

    expect(confirmDialog()).toBeNull();
    expect(server.calls).toEqual([]);
  });

  it("clears the password when the dialog closes without saving", async () => {
    mount();
    await flush();
    fill("set-password", "typed-not-saved");
    fill("set-password-confirm", "typed-not-saved");
    await flush();
    open.value = false;
    await flush();
    open.value = true;
    await flush();
    expect(value("set-password")).toBe("");
    expect(value("set-password-confirm")).toBe("");
    expect(server.calls).toEqual([]);
  });

  it("clears the password after a failed save and stays open", async () => {
    server.fail = true;
    mount();
    await flush();
    fill("set-password", "a-new-password");
    fill("set-password-confirm", "a-new-password");
    await submit();
    await confirmSave();
    expect(server.calls).toHaveLength(1);
    expect(closes).not.toContain(false);
    expect(value("set-password")).toBe("");
    expect(value("set-password-confirm")).toBe("");
  });
});
