import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { createApp, nextTick, type App } from "vue";
import { createPinia, setActivePinia } from "pinia";
import { i18n } from "@/i18n";
import { apiTokensApi, type CreateAPITokenResponse } from "@/api/apiTokens";
import UserProfile from "../UserProfile.vue";

vi.mock("@/composables/useToast", () => ({ useToast: () => ({ toast: vi.fn() }) }));

let app: App | null = null;

async function flush() {
  for (let i = 0; i < 6; i++) {
    await new Promise(resolve => setTimeout(resolve, 0));
    await nextTick();
  }
}

const button = (label: string) =>
  [...document.querySelectorAll("button")].find(el => el.textContent?.trim() === label);

beforeEach(() => {
  vi.spyOn(apiTokensApi, "listTokens").mockResolvedValue({ status: "success", data: [] });
});

afterEach(() => {
  app?.unmount();
  app = null;
  document.body.innerHTML = "";
  vi.restoreAllMocks();
});

it("creates one token when Enter is pressed twice, and keeps its secret on screen", async () => {
  let respond!: (value: { status: "success"; data: CreateAPITokenResponse }) => void;
  const create = vi.spyOn(apiTokensApi, "createToken").mockReturnValue(new Promise(resolve => { respond = resolve; }));
  const pinia = createPinia();
  setActivePinia(pinia);
  const host = document.createElement("div");
  document.body.append(host);
  app = createApp(UserProfile).use(pinia).use(i18n);
  app.mount(host);
  await flush();
  host.querySelector<HTMLButtonElement>('button[aria-haspopup="dialog"]')!.click();
  await flush();
  const name = document.querySelector<HTMLInputElement>("#token-name")!;
  name.value = "deploy";
  name.dispatchEvent(new Event("input", { bubbles: true }));
  await nextTick();

  name.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
  name.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
  await flush();
  expect(create).toHaveBeenCalledOnce();

  respond({ status: "success", data: {
    token: "logchef_secret",
    api_token: { id: 1, user_id: 1, name: "deploy", prefix: "logchef", expired: false, created_at: "", updated_at: "", scopes: [] },
  } });
  await flush();
  expect(document.body.textContent).toContain("logchef_secret");

  document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true }));
  document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
  await flush();
  expect(document.body.textContent).toContain("logchef_secret");

  button(i18n.global.t("ui.iVeCopiedMyToken"))!.click();
  await flush();
  expect(document.body.textContent).not.toContain("logchef_secret");
});
