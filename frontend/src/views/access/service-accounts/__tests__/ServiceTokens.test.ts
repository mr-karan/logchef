import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { createApp, nextTick, type App } from "vue";
import { createPinia, setActivePinia } from "pinia";
import { i18n } from "@/i18n";
import type { CreateAPITokenResponse } from "@/api/apiTokens";
import { serviceAccountsApi } from "@/api/serviceAccounts";
import type { User } from "@/types";
import ServiceTokens from "../ServiceTokens.vue";

vi.mock("@/composables/useToast", () => ({ useToast: () => ({ toast: vi.fn() }) }));

const account = { id: "7", email: "bot@example.com", full_name: "Deploy bot", role: "member", status: "active" } as unknown as User;

let app: App | null = null;

async function flush() {
  for (let i = 0; i < 6; i++) {
    await new Promise(resolve => setTimeout(resolve, 0));
    await nextTick();
  }
}

const buttons = (label: string) =>
  [...document.querySelectorAll("button")].filter(el => el.textContent?.trim() === label);

beforeEach(() => {
  vi.spyOn(serviceAccountsApi, "listServiceAccounts").mockResolvedValue({ status: "success", data: [account] });
  vi.spyOn(serviceAccountsApi, "listTokens").mockResolvedValue({ status: "success", data: [] });
  vi.spyOn(serviceAccountsApi, "listTeams").mockResolvedValue({ status: "success", data: [] });
});

afterEach(() => {
  app?.unmount();
  app = null;
  document.body.innerHTML = "";
  vi.restoreAllMocks();
});

it("creates one token on a double click, and keeps its secret on screen", async () => {
  let respond!: (value: { status: "success"; data: CreateAPITokenResponse }) => void;
  const create = vi.spyOn(serviceAccountsApi, "createToken").mockReturnValue(new Promise(resolve => { respond = resolve; }));
  const pinia = createPinia();
  setActivePinia(pinia);
  const host = document.createElement("div");
  document.body.append(host);
  app = createApp(ServiceTokens).use(pinia).use(i18n);
  app.mount(host);
  await flush();
  buttons(i18n.global.t("access.createToken"))[0].click();
  await flush();

  const submit = buttons(i18n.global.t("access.createToken")).at(-1)!;
  submit.click();
  submit.click();
  await flush();
  expect(create).toHaveBeenCalledOnce();

  respond({ status: "success", data: {
    token: "logchef_secret",
    api_token: { id: 1, user_id: 7, name: "Deploy bot token", prefix: "logchef", expired: false, created_at: "", updated_at: "", scopes: [] },
  } });
  await flush();
  expect(document.body.textContent).toContain("logchef_secret");

  document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true }));
  document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
  await flush();
  expect(document.body.textContent).toContain("logchef_secret");

  buttons(i18n.global.t("access.copiedToken"))[0].click();
  await flush();
  expect(document.body.textContent).not.toContain("logchef_secret");
});
