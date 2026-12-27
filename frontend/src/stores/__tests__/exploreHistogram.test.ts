import { beforeEach, expect, it, vi } from "vitest";
import { createPinia, setActivePinia } from "pinia";
import { reactive } from "vue";
import type { SavedView } from "@/api/savedViews";
import { useSavedViewsStore } from "../savedViews";
import { useExploreHistogramStore } from "../exploreHistogram";

const sources = vi.hoisted(() => ({ state: null as unknown as { currentSourceDetails: unknown } }));
vi.mock("@/stores/sources", () => ({ useSourcesStore: () => sources.state }));

const columns = (...names: string[]) => names.map(name => ({ name, type: "String" }));

function grouped(id: number, group_by: string): SavedView {
  return {
    id, source_id: 5, scope: "personal", name: `view ${id}`, description: "", definition: { version: 1, group_by },
    is_default: false, managed: false, revision: 1, created_at: "", updated_at: "", can_edit: true, can_set_default: true,
  };
}

beforeEach(() => {
  setActivePinia(createPinia());
  localStorage.clear();
  sources.state = reactive({ currentSourceDetails: { source_type: "clickhouse", columns: columns("level", "host") } });
});

it("remembers the last grouping of each source, including No Grouping", () => {
  const views = useSavedViewsStore();
  const histogram = useExploreHistogramStore();
  const open = (teamId: number, sourceId: number) => {
    views.enter(teamId, sourceId, { views: [], default_view_id: null }, null);
    return histogram.groupByField;
  };
  expect(open(2, 5)).toBe("");
  histogram.setGroupByField("level");
  expect(open(2, 6)).toBe("");
  // Another team that reads the source sees the same fields.
  expect(open(3, 5)).toBe("level");
  histogram.setGroupByField("");
  open(2, 6);
  expect(open(2, 5)).toBe("");
  expect(localStorage.getItem("logchef-histogramGroupBy-5")).toBe("");
});

it("lets a view that sets a grouping win and leaves the remembered one alone", () => {
  localStorage.setItem("logchef-histogramGroupBy-5", "level");
  const views = useSavedViewsStore();
  const histogram = useExploreHistogramStore();
  views.enter(2, 5, { views: [grouped(1, "host"), grouped(2, "")], default_view_id: null }, 1);
  expect(histogram.groupByField).toBe("host");
  views.pick(2);
  expect(histogram.groupByField).toBe("");
  histogram.setGroupByField("host");
  expect(views.isModified).toBe(true);
  views.pick(null);
  expect(histogram.groupByField).toBe("level");
});

it("skips a grouping whose column the ClickHouse table no longer has", () => {
  localStorage.setItem("logchef-histogramGroupBy-5", "level");
  useSavedViewsStore().enter(2, 5, { views: [], default_view_id: null }, null);
  const histogram = useExploreHistogramStore();
  sources.state.currentSourceDetails = { source_type: "clickhouse", columns: columns("host") };
  expect(histogram.groupByField).toBe("");
  // The other stores list only part of their fields, and accept any name.
  sources.state.currentSourceDetails = { source_type: "loki", columns: columns("host") };
  expect(histogram.groupByField).toBe("level");
});

it("groups by the severity field until something else is picked, and does not store it", () => {
  const views = useSavedViewsStore();
  const histogram = useExploreHistogramStore();
  const show = (details: Record<string, unknown>) => {
    sources.state.currentSourceDetails = { _meta_severity_field: "level", ...details };
    return histogram.groupByField;
  };
  const clickhouse = { source_type: "clickhouse", columns: columns("level", "host") };
  views.enter(2, 5, { views: [grouped(1, "host"), grouped(2, "")], default_view_id: null }, null);
  expect(show(clickhouse)).toBe("level");
  expect(show({ ...clickhouse, columns: columns("host") })).toBe("");
  expect(show({ ...clickhouse, _meta_severity_field: undefined })).toBe("");
  // VictoriaLogs lists only part of its fields.
  expect(show({ source_type: "victorialogs", columns: columns("host") })).toBe("level");
  expect(show({ source_type: "loki", columns: columns("level") })).toBe("");

  show(clickhouse);
  views.pick(1);
  expect(histogram.groupByField).toBe("host");
  views.pick(2);
  expect(histogram.groupByField).toBe("");
  views.pick(null);
  expect(histogram.groupByField).toBe("level");
  expect(localStorage.getItem("logchef-histogramGroupBy-5")).toBeNull();

  histogram.setGroupByField("");
  expect(histogram.groupByField).toBe("");
});
