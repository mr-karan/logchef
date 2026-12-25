import { ResizeObserver as PolyfillResizeObserver } from "@juggle/resize-observer";
import { VisStackedBarSelectors } from "@unovis/vue";
import { createPinia, setActivePinia } from "pinia";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { createApp, h, markRaw } from "vue";
import { exploreApi } from "@/api/explore";
import { i18n } from "@/i18n";
import { useExploreHistogramStore } from "@/stores/exploreHistogram";
import type { EpochMs, ZoneId } from "@/utils/timeWindow";
import LogHistogram from "../LogHistogram.vue";

markRaw(PolyfillResizeObserver.prototype);

// jsdom cannot measure the axis labels.
vi.mock("@unovis/vue", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@unovis/vue")>()),
  VisAxis: { render: () => null },
}));

let cleanup = () => {};

beforeEach(() => {
  // Unovis draws nothing in a container without a size.
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(600);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(90);
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("draws a small count but no bar for a group without logs", async () => {
  vi.spyOn(exploreApi, "getHistogramData").mockResolvedValue({
    status: "success",
    data: {
      granularity: "1m",
      data: [
        { bucket: "2026-12-22T10:00:00Z", log_count: 5000, group_value: "INFO" },
        { bucket: "2026-12-22T10:01:00Z", log_count: 1, group_value: "WARN" },
        { bucket: "2026-12-22T10:02:00Z", log_count: 5000, group_value: "INFO" },
      ],
    },
  });
  const pinia = createPinia();
  setActivePinia(pinia);
  const store = useExploreHistogramStore();
  store.setGroupByField("severity");
  await store.fetchHistogramData({
    teamId: 1,
    sourceId: 1,
    variables: [],
    queryText: "*",
    queryTimeout: 10,
    window: {
      start: Date.parse("2026-12-22T10:00:00Z") as EpochMs,
      end: Date.parse("2026-12-22T10:03:00Z") as EpochMs,
      zone: "UTC" as ZoneId,
    },
  });

  const element = document.createElement("div");
  document.body.append(element);
  const app = createApp({ render: () => h(LogHistogram, { groupBy: "severity" }) });
  app.use(pinia).use(i18n).mount(element);
  cleanup = () => {
    app.unmount();
    element.remove();
  };

  const bars = () => element.querySelectorAll(`.${VisStackedBarSelectors.bar}`);
  await vi.waitFor(() => expect(bars().length).toBeGreaterThan(0));
  // Three buckets and two groups, but only three groups have logs.
  expect(bars()).toHaveLength(3);
});
