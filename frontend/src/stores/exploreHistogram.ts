import { defineStore } from "pinia";
import { computed, ref, watch } from "vue";
import { exploreApi, type HistogramDataPoint } from "@/api/explore";
import type { TemplateVariable } from "@/api/logchefql";
import { calculateOptimalGranularity } from '@/services/HistogramService';
import { useActiveSavedViewStore } from "@/stores/activeSavedView";
import { useSavedViewsStore } from "@/stores/savedViews";
import { useSourcesStore } from "@/stores/sources";
import { toRfc3339, type ResolvedWindow } from "@/utils/timeWindow";

interface HistogramState {
  data: HistogramDataPoint[];
  isLoading: boolean;
  error: string | null;
  notice: string | null;
  granularity: string | null;
}

// Fields belong to the source, so every team that reads it shares one grouping.
const groupByKey = (sourceId: number) => `logchef-histogramGroupBy-${sourceId}`;

function readGroupBy(sourceId: number): string | null {
  try {
    return localStorage.getItem(groupByKey(sourceId));
  } catch {
    return null;
  }
}

export const useExploreHistogramStore = defineStore("exploreHistogram", () => {
  const activeView = useActiveSavedViewStore();
  const savedViews = useSavedViewsStore();
  const sources = useSourcesStore();
  const sourceId = computed(() => activeView.scope?.sourceId ?? null);
  const state = ref<HistogramState>({
    data: [],
    isLoading: false,
    error: null,
    notice: null,
    granularity: null,
  });
  // The last grouping picked for the source outside a view that sets one. Null when none was.
  const sourceGroupBy = ref<string | null>(null);
  watch(sourceId, (id) => {
    sourceGroupBy.value = id === null ? null : readGroupBy(id);
  }, { immediate: true, flush: "sync" });

  // Cancels a superseded histogram fetch so a slower earlier request can't
  // overwrite the results of a newer one (last-writer-wins race). See #101.
  let inFlightController: AbortController | null = null;

  const histogramData = computed(() => state.value.data);
  const isLoadingHistogram = computed(() => state.value.isLoading);
  const histogramError = computed(() => state.value.error);
  const histogramNotice = computed(() => state.value.notice);
  const histogramGranularity = computed(() => state.value.granularity);
  /** The field the chart groups by. Empty means no grouping. */
  const groupByField = computed(() => {
    const source = sources.currentSourceDetails;
    // Loki counts groups with extra queries over the whole range, so it has no default.
    const severity = source?.source_type === "loki" ? "" : source?._meta_severity_field ?? "";
    const field = savedViews.groupBy ?? sourceGroupBy.value ?? severity;
    // ClickHouse rejects a column the table no longer has, so such a grouping is skipped.
    const columns = source?.source_type === "clickhouse" ? source.columns : undefined;
    return !columns?.length || columns.some((column) => column.name === field) ? field : "";
  });

  function clearHistogramData() {
    // Cancel any in-flight fetch so its late response can't repopulate the data
    // we're clearing (e.g. on source change). See #101.
    if (inFlightController) {
      inFlightController.abort();
      inFlightController = null;
    }
    state.value.data = [];
    state.value.error = null;
    state.value.notice = null;
    state.value.granularity = null;
    state.value.isLoading = false;
  }

  /** Changes the active view's grouping when it sets one, otherwise the one this browser keeps for the source. */
  function setGroupByField(field: string) {
    if (savedViews.groupBy !== null) return savedViews.setGroupBy(field);
    sourceGroupBy.value = field;
    if (sourceId.value === null) return;
    try {
      localStorage.setItem(groupByKey(sourceId.value), field);
    } catch (error) {
      console.error("Error saving the histogram grouping to localStorage:", error);
    }
  }

  async function fetchHistogramData(options: {
    teamId: number;
    sourceId: number;
    variables: TemplateVariable[];
    extraStreamFilters?: string[];
    queryText: string;
    window: ResolvedWindow;
    queryTimeout: number;
  }) {
    const { teamId, sourceId, variables, queryText, window } = options;

    if (!queryText) {
      clearHistogramData();
      state.value.error = "Run a query first to see the histogram";
      return;
    }

    // Supersede any earlier in-flight fetch so its response can't overwrite
    // this newer one (#101).
    inFlightController?.abort();
    const controller = new AbortController();
    inFlightController = controller;

    state.value.isLoading = true;
    state.value.error = null;
    state.value.notice = null;

    try {
      const startISO = toRfc3339(window.start);
      const endISO = toRfc3339(window.end);
      const response = await exploreApi.getHistogramData(sourceId, {
        extra_stream_filters: options.extraStreamFilters,
        query_text: queryText,
        limit: 100,
        window: calculateOptimalGranularity(startISO, endISO),
        // Day buckets align to the zone the labels show.
        timezone: window.zone,
        start_time: startISO,
        end_time: endISO,
        group_by: groupByField.value || undefined,
        query_timeout: options.queryTimeout,
        variables: variables.length > 0 ? variables : undefined,
      }, teamId, controller.signal);

      // A newer fetch started (or this one was cancelled) while awaiting: drop
      // the result so it can't clobber fresher data (#101).
      if (inFlightController !== controller) return;

      state.value.data = response.data?.data || [];
      state.value.granularity = response.data?.granularity || null;
      state.value.notice = response.data?.notice || null;
      state.value.error = response.data ? null : "Failed to fetch histogram data";
    } catch (error) {
      // A cancelled/superseded fetch must stay silent, leaving the newer fetch's
      // state (or the cleared state) untouched.
      if (inFlightController !== controller) return;
      clearHistogramData();
      state.value.error = error instanceof Error ? error.message : String(error);
    } finally {
      // Only clear loading/controller if this run is still the active one; a
      // superseded run must not flip the newer run's loading flag.
      if (inFlightController === controller) {
        inFlightController = null;
        state.value.isLoading = false;
      }
    }
  }

  return {
    histogramData,
    isLoadingHistogram,
    histogramError,
    histogramNotice,
    histogramGranularity,
    groupByField,

    clearHistogramData,
    setGroupByField,
    fetchHistogramData,
  };
});
