import { afterEach, expect, it, vi } from "vitest";
import { createApp, defineComponent, h, nextTick, type App } from "vue";
import { i18n } from "@/i18n";
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog";
import { copyText } from "../clipboard";

let app: App | null = null;

afterEach(() => {
  app?.unmount();
  app = null;
  document.body.innerHTML = "";
  Reflect.deleteProperty(document, "execCommand");
});

// jsdom has no Clipboard API, like a browser on a plain-http page.
it("copies from inside an open dialog without the Clipboard API", async () => {
  let copied: string | undefined;
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: vi.fn(() => {
      const focused = document.activeElement;
      if (!(focused instanceof HTMLTextAreaElement)) return false;
      copied = focused.value.slice(focused.selectionStart, focused.selectionEnd);
      return true;
    }),
  });
  const host = document.createElement("div");
  document.body.append(host);
  app = createApp(defineComponent({
    render: () => h(Dialog, { open: true }, () => h(DialogContent, null, () => [
      h(DialogTitle, null, () => "Token"),
      h("button", { id: "copy" }, "Copy"),
    ])),
  })).use(i18n);
  app.mount(host);
  await nextTick();
  await new Promise(resolve => setTimeout(resolve, 0));
  const button = document.querySelector<HTMLButtonElement>("#copy")!;
  button.focus();

  await copyText("secret-token");

  expect(copied).toBe("secret-token");
  expect(document.activeElement).toBe(button);
  expect(document.querySelector("textarea")).toBeNull();
});
