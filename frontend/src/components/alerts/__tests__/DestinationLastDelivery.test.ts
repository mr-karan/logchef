import { describe, expect, it } from "vitest";
import { createApp, h } from "vue";
import { i18n } from "@/i18n";
import DestinationLastDelivery from "../DestinationLastDelivery.vue";
import type { DestinationDelivery } from "@/api/notificationDestinations";

function render(delivery?: DestinationDelivery): string {
  const element = document.createElement("div");
  const app = createApp({ render: () => h(DestinationLastDelivery, { delivery }) });
  app.use(i18n).mount(element);
  try {
    return element.textContent ?? "";
  } finally {
    app.unmount();
  }
}

describe("destination last delivery", () => {
  it("shows nothing before a delivery or after a clean one", () => {
    expect(render()).toBe("");
    expect(render({ at: "2026-12-09T10:00:00Z", status: "sent" })).toBe("");
  });
  it("shows a partly refused delivery with the URLs that failed", () => {
    const text = render({ at: "2026-12-09T10:00:00Z", status: "sent", error: "alertmanager delivery failed at 1 of 2 URLs: am-1.example.com: status 503" });
    expect(text).toContain("Last delivery reached some receivers");
    expect(text).toContain("am-1.example.com: status 503");
  });
  it("shows a failed and an interrupted delivery", () => {
    expect(render({ at: "2026-12-09T10:00:00Z", status: "failed", error: "status 400" })).toContain("Last delivery failed");
    expect(render({ at: "2026-12-09T10:00:00Z", status: "unknown" })).toContain("Last delivery interrupted");
  });
});
