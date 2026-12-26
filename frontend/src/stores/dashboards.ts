import { defineStore } from "pinia";
import { computed, markRaw } from "vue";
import { useBaseStore } from "@/stores/base";
import { useMetaStore } from "@/stores/meta";
import {
  dashboardsApi,
  dashboardPanelApi,
  type Dashboard,
  type DashboardPanel,
  type DashboardPanelQuery,
  type DashboardPanels,
  type DashboardQueryPanel,
  type DashboardSummary,
  dashboardNeedsReload,
  type DashboardViz,
  type PanelInterval,
  type CreateDashboardRequest,
  type UpdateDashboardRequest,
  type HistogramRequestBody,
  type SqlQueryRequestBody,
  type PanelQueryLanguage,
  type CacheDirective,
} from "@/api/dashboards";
import { countFrame, resultFrame, type PanelFrame } from "@/utils/panelFrame";
import type { AggregationInfo, QueryStats } from "@/api/explore";
import {
  addPanelToTab,
  dashboardTab,
  moveItem,
  movePanelToTab,
  newQueryPanel,
  panelTabId,
  reflowTab,
  removeTab,
  switchPanelKind,
  tabLayout,
  trimDashboardGroupBy,
  validatePanelsBlob,
  validTabTitle,
  withTabLayout,
  MAX_DASHBOARD_PANELS,
  MAX_DASHBOARD_TABS,
  type PanelBuilderKind,
} from "@/utils/dashboardPanels";
import {
  epochMs,
  formatInZone,
  relativeWindow,
  zoneOffsetMs,
  resolveWindow,
  toRfc3339,
  type BucketAlignment,
  type ResolvedWindow,
  type TimeWindow,
} from "@/utils/timeWindow";
import { usePreferencesStore } from "@/stores/preferences";
import { unwrap, type APIErrorResponse } from "@/api/types";
import { stableStringify } from "@/utils/stableStringify";
import { isAbortError } from "@/api/error-handler";
import { createConcurrencyLimiter } from "@/utils/promisePool";
import {
  classifyPanelError,
  clampTableLimit,
  execSignature,
  resolveEffectiveCacheTtl,
  resolveExecutedRange,
  resolveInterval,
  resolvePanelRange,
  zoneOffsetChange,
} from "@/utils/dashboardRuntime";
import { parseGranularityToMilliseconds } from "@/utils/histogram-chart";
import { i18n } from "@/i18n";

// Number of panel fetches allowed in flight at once. A 24-panel dashboard would
// otherwise fire 24 (or 48, counting the logchefql translate step) requests at
// once; this keeps the backend from being stampeded on load/refresh. The limit
// spans refreshes and tab switches, so a tab shown while another still loads
// waits for a free slot.
const PANEL_FETCH_CONCURRENCY = 4;

// A burst of time-picker emissions (partial date entry, quick-range flips) each
// mutate the range; coalesce them into a single panel refresh instead of firing
// a full refreshAllPanels per emission.
const REFRESH_COALESCE_MS = 80;

const DEFAULT_WINDOW: TimeWindow = { kind: "relative", spec: "15m" };

// UI fallback for the "Default" cache-TTL label shown in the edit toolbar when
// the server advertises no policy (old server). The authoritative default now
// comes from the server's dashboard_cache.default_ttl_seconds (see meta store);
// this constant is only the last-resort display fallback.
export const DEFAULT_DASHBOARD_CACHE_TTL_SECONDS = 600;
type PanelStatus = "idle" | "loading" | "success" | "empty" | "error" | "locked" | "unsupported";

export interface PanelState {
  status: PanelStatus;
  frame?: PanelFrame;
  stats?: QueryStats;
  error?: string;
  range?: ResolvedWindow;
  querySignature?: string;
  /** When the server cache entry behind the frame expires. Absent when the result was not cached. */
  cachedUntil?: number;
  /** The window the query ran with, and whether a fixed interval was raised to fit the range. */
  interval?: PanelInterval;
  intervalRaised?: boolean;
  /** Set when a LogchefQL query aggregates: the frame is its result, not log rows. */
  aggregation?: AggregationInfo;
  /** How the backend aligned an aggregation's time buckets, for the chart's gap fill. */
  alignment?: BucketAlignment;
}


// What one refresh runs its panels with. A tab shown after the refresh began
// runs with the same range and cache, so every tab shows the same window.
interface RefreshRun {
  nowMs: number;
  effTtl: number;
  range: ResolvedWindow;
  cache?: CacheDirective;
  signal: AbortSignal;
  // Queued and in-flight panels, so a tab shown twice queues each once. The
  // controller cancels one panel and leaves the rest of the refresh running.
  queued: Map<string, AbortController>;
  completed: Set<string>;
}

interface DashboardsState {
  dashboards: DashboardSummary[];
  current: Dashboard | null;
  panelStates: Record<string, PanelState>;
  // The tab the viewer asked for, from the URL. It may name a tab the shown
  // blob lacks; `activeTabId` resolves it.
  requestedTabId: string | null;
  window: TimeWindow;
  // The range actually EXECUTED by the most recent refresh (snapped/moving),
  // for toolbar display. Distinct from `effectiveRange` (the user's SELECTED
  // range). null until the first refresh runs.
  appliedRange: ResolvedWindow | null;
  refreshIntervalMs: number;
  // Edit mode. `editDraft` is the working copy of the panel blob being mutated;
  // `editSnapshotJson` is the JSON of the blob at the moment Edit was entered,
  // used for a cheap dirty comparison. `previewState` backs the panel editor's
  // Preview button (executed through the same path as live panels).
  isEditing: boolean;
  editDraft: DashboardPanels | null;
  editSnapshotJson: string | null;
  // Working copies of the dashboard's name and description, edited alongside
  // the panel blob and sent with it on save.
  editName: string;
  editDescription: string;
  previewState: PanelState | null;
}

// Panel results that are final for the current query and time range.
const FINISHED_PANEL_STATUSES: ReadonlySet<PanelStatus> = new Set(["success", "empty", "error", "locked"]);

/**
 * A patch for one draft panel. `query` merges into the panel's query and a
 * key set to undefined is removed; `viz` replaces the visualization whole, so
 * a type change never leaves another type's options behind.
 */
export interface DraftPanelPatch {
  title?: string;
  team_id?: number;
  source_id?: number;
  query?: Partial<DashboardPanelQuery>;
  viz?: DashboardViz;
}

function withoutUndefined<T extends object>(value: T): T {
  const out = { ...value } as Record<string, unknown>;
  for (const key of Object.keys(out)) {
    if (out[key] === undefined) delete out[key];
  }
  return out as T;
}

function newPanelId(): string {
  return typeof crypto !== "undefined" && "randomUUID" in crypto
    ? crypto.randomUUID()
    : `p-${Math.random().toString(36).slice(2, 10)}`;
}

// A tab id sits in the URL, so it is short. It only has to be unique in its dashboard.
function newTabId(taken: ReadonlySet<string>): string {
  for (;;) {
    const id = `t${Math.random().toString(36).slice(2, 8)}`;
    if (!taken.has(id)) return id;
  }
}

type DashboardResult = { success: boolean; data?: Dashboard | null; error?: APIErrorResponse };

function refused(message: string): DashboardResult {
  return { success: false, error: { status: "error", error_type: "ValidationError", message } };
}

/** Deep clone a JSON-serializable panel blob (breaks all reactive references). */
function cloneBlob(blob: DashboardPanels): DashboardPanels {
  return JSON.parse(JSON.stringify(blob));
}

export const useDashboardsStore = defineStore("dashboards", () => {
  const state = useBaseStore<DashboardsState>({
    dashboards: [],
    current: null,
    panelStates: {},
    requestedTabId: null,
    window: DEFAULT_WINDOW,
    appliedRange: null,
    refreshIntervalMs: 0,
    isEditing: false,
    editDraft: null,
    editSnapshotJson: null,
    editName: "",
    editDescription: "",
    previewState: null,
  });

  // Server dashboard-cache policy source. Read fresh per refresh so a late
  // /meta load (or a policy change) is picked up without reloading the store.
  const metaStore = useMetaStore();

  // Non-reactive: the controller aborting the in-flight refresh batch.
  let refreshAbort: AbortController | null = null;
  // Non-reactive: the latest refresh, for a tab that is shown after it began.
  let refreshRun: RefreshRun | null = null;
  // One pool for every panel a refresh or a tab switch runs.
  const limitPanelFetch = createConcurrencyLimiter(PANEL_FETCH_CONCURRENCY);
  // Non-reactive: the controller aborting an in-flight panel preview.
  let previewAbort: AbortController | null = null;
  // Non-reactive: controllers for single-panel executions (add/edit re-renders),
  // keyed by panel id so a re-run supersedes its own prior in-flight request and
  // teardown can cancel them all (fixes the previously-untracked controller).
  const singlePanelAborts = new Map<string, AbortController>();
  // Non-reactive: coalescing timer for time-range-driven refreshes.
  let refreshCoalesceTimer: ReturnType<typeof setTimeout> | null = null;
  // Non-reactive: monotonic load token. A loadDashboard response is applied only
  // if its token is still current; clearCurrent/unmount and newer loads bump it
  // so a slow/late GET can't repopulate the store for a dashboard we left.
  let loadToken = 0;
  // Capture the edited row and revision before a background read can replace current.
  let editDashboardId: number | null = null;
  let editBaseRevision: number | null = null;
  // Set when a save from this draft was refused as stale, so discarding reloads the latest.
  let editConflicted = false;

  const dashboards = computed(() => state.data.value.dashboards);
  const current = computed(() => state.data.value.current);
  const panelStates = computed(() => state.data.value.panelStates);
  const preferencesStore = usePreferencesStore();
  const timeWindow = computed(() => state.data.value.window);
  const appliedRange = computed(() => state.data.value.appliedRange);
  const refreshIntervalMs = computed(() => state.data.value.refreshIntervalMs);

  const isEditing = computed(() => state.data.value.isEditing);
  const editDraft = computed(() => state.data.value.editDraft);
  const editName = computed(() => state.data.value.editName);
  const editDescription = computed(() => state.data.value.editDescription);
  const previewState = computed(() => state.data.value.previewState);
  const needsReload = computed(() => (current.value ? dashboardNeedsReload(current.value) : false));
  // The blob on screen: the draft while editing, else the loaded dashboard.
  const shownBlob = computed<DashboardPanels | null>(() => {
    const { editDraft: draft, current } = state.data.value;
    if (draft) return draft;
    return current && !current.corrupt ? current.panels : null;
  });
  // The tab on screen: the requested one, or the first when the shown blob has no such tab.
  const activeTabId = computed(() => {
    const blob = shownBlob.value;
    return blob ? dashboardTab(blob, state.data.value.requestedTabId)?.id ?? null : null;
  });
  // A corrupt dashboard has no panels to edit; its creator repairs it through the API.
  const canEdit = computed(() => {
    const current = state.data.value.current;
    return current?.can_edit === true && !current.corrupt && !needsReload.value;
  });
  // Dirty when the working draft diverges from the snapshot taken on entering edit.
  const isDirty = computed(() => {
    const { editDraft: draft, current, editName, editDescription } = state.data.value;
    if (!state.data.value.isEditing || !draft) return false;
    if (current && (editName.trim() !== current.name || editDescription.trim() !== current.description)) {
      return true;
    }
    return stableStringify(draft) !== state.data.value.editSnapshotJson;
  });

  const effectiveRange = computed<ResolvedWindow>(() =>
    resolveWindow(state.data.value.window, preferencesStore.zone, epochMs(Date.now())),
  );

  // Resolve the range to EXECUTE for a refresh, anchored on a caller-supplied
  // `nowMs` (captured once per refresh — do NOT read the memoized effectiveRange
  // here, that's what freezes `now`). Classifies the current selection, resolves
  // the unsnapped base range in the preference zone, then delegates the
  // snap/moving-window decision to the pure resolveAppliedRange.
  function computeAppliedRange(nowMs: number, effTtlSeconds: number): ResolvedWindow {
    return resolveExecutedRange(state.data.value.window, preferencesStore.zone, nowMs, effTtlSeconds);
  }

  // A panel that pins its own range queries it in place of the dashboard range.
  function panelRange(panel: DashboardPanel, dashboardRange: ResolvedWindow, nowMs: number, effTtlSeconds: number): ResolvedWindow {
    if (panel.locked) return dashboardRange;
    return resolvePanelRange({ panelRange: panel.query.range, dashboardRange, nowMs, effTtlSeconds });
  }

  // VictoriaLogs keeps the UTC offset of the range start for every count
  // bucket. After a daylight-saving change inside the range, a bucket longer
  // than one hour sits off local midnight, and the panel says so.
  function fixedOffsetNotice(range: ResolvedWindow, window: string): string | null {
    const step = parseGranularityToMilliseconds(window);
    if (!step || step <= 3_600_000) return null;
    const change = zoneOffsetChange(range);
    if (!change) return null;
    const offset = (ms: number) => {
      const minutes = Math.abs(ms) / 60_000;
      return `UTC${ms < 0 ? "-" : "+"}${String(Math.floor(minutes / 60)).padStart(2, "0")}:${String(minutes % 60).padStart(2, "0")}`;
    };
    return i18n.global.t("dashboards.fixedOffsetNotice", {
      zone: range.zone,
      at: formatInZone(change.at, range.zone, { year: "numeric", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }, i18n.global.locale.value),
      before: offset(change.beforeMs),
      after: offset(change.afterMs),
    });
  }

  // Loki starts every count bucket at a multiple of the window since the
  // epoch, in UTC. When the zone's offset is not a multiple of the window, the
  // buckets do not start on local boundaries, and the panel says so.
  function utcBucketNotice(range: ResolvedWindow, window: string): string | null {
    const step = parseGranularityToMilliseconds(window);
    if (!step) return null;
    const offsets = [zoneOffsetMs(range.start, range.zone), zoneOffsetMs(range.end, range.zone)];
    if (offsets.every((offset) => offset % step === 0)) return null;
    return i18n.global.t("dashboards.utcBucketNotice", { zone: range.zone });
  }

  function countAlignment(language: PanelQueryLanguage): BucketAlignment {
    if (language === "logsql") return "fixed-offset";
    if (language === "logql") return "utc";
    return "calendar";
  }

  function isNativeLanguage(language: PanelQueryLanguage): boolean {
    return language === "clickhouse-sql" || language === "logsql" || language === "logql";
  }

  function getPanelState(panelId: string): PanelState {
    return state.data.value.panelStates[panelId] ?? { status: "idle" };
  }

  function setPanelState(panelId: string, next: PanelState) {
    if (next.frame) markRaw(next.frame);
    state.data.value.panelStates = {
      ...state.data.value.panelStates,
      [panelId]: next,
    };
  }

  // ---- CRUD ---------------------------------------------------------------

  async function fetchDashboards() {
    return await state.callApi<DashboardSummary[]>({
      apiCall: () => dashboardsApi.list(),
      operationKey: "fetchDashboards",
      showToast: false,
      defaultData: [],
      onSuccess: (data) => {
        state.data.value.dashboards = data ?? [];
      },
    });
  }

  function applyDefaultTimeRange(dashboard: Dashboard | null) {
    const defaultRange = dashboard && !dashboard.corrupt ? dashboard.panels.default_time_range : undefined;
    const defaultWindow = defaultRange ? relativeWindow(defaultRange) : null;
    if (defaultWindow) state.data.value.window = defaultWindow;
  }

  async function loadDashboard(id: number, { discardDraft = false } = {}) {
    // Claim a load generation. The GET itself isn't abortable (shared API
    // surface), so the token is the guard: apply the response only if it's
    // still the newest load and the view hasn't been torn down.
    const token = ++loadToken;
    const result = await state.callApi<Dashboard>({
      apiCall: () => dashboardsApi.get(id),
      operationKey: "loadDashboard",
      showToast: false,
    });
    // A newer load started, or clearCurrent() ran (unmount / navigation).
    // Discard this stale GET so it can't repopulate the store or fire a panel
    // refresh for a dashboard we're no longer viewing.
    if (token !== loadToken) return result;
    if (result.success) {
      if (discardDraft) {
        // Stop draft-only runs only once the draft is really going away; a failed
        // reload keeps the user editing with those panels intact.
        abortPreview();
        abortSinglePanels();
        resetEdit();
      }
      state.data.value.current = result.data ?? null;
      state.data.value.panelStates = {};
      // A dashboard with a saved default opens in that range; one without keeps
      // the range the viewer already has.
      applyDefaultTimeRange(state.data.value.current);
      if (state.data.value.current) {
        await refreshAllPanels();
      }
    }
    return result;
  }

  // The list page fetches summaries when it mounts, so a create never patches the list.
  async function createDashboard(req: CreateDashboardRequest) {
    return await state.callApi<Dashboard>({
      apiCall: () => dashboardsApi.create(req),
      operationKey: "createDashboard",
      successMessage: i18n.global.t("dashboards.dashboardCreated"),
    });
  }

  async function deleteDashboard(id: number) {
    return await state.callApi<{ id: number }>({
      apiCall: () => dashboardsApi.remove(id),
      operationKey: `deleteDashboard-${id}`,
      successMessage: i18n.global.t("dashboards.dashboardDeleted"),
      onSuccess: () => {
        state.data.value.dashboards = state.data.value.dashboards.filter((d) => d.id !== id);
        if (state.data.value.current?.id === id) {
          state.data.value.current = null;
        }
      },
    });
  }

  // ---- Time range + refresh interval --------------------------------------

  // Collapse a burst of range changes into one refresh. refreshAllPanels still
  // aborts any in-flight batch, so the final scheduled call wins cleanly.
  function scheduleRefresh() {
    if (refreshCoalesceTimer !== null) clearTimeout(refreshCoalesceTimer);
    refreshCoalesceTimer = setTimeout(() => {
      refreshCoalesceTimer = null;
      void refreshAllPanels();
    }, REFRESH_COALESCE_MS);
  }

  function setWindow(next: TimeWindow) {
    state.data.value.window = next;
    scheduleRefresh();
  }

  function setRefreshInterval(ms: number) {
    state.data.value.refreshIntervalMs = ms;
  }

  // ---- Panel execution ----------------------------------------------------

  // Resolve a panel's query to the native query text the histogram endpoint wants
  // (SQL for ClickHouse sources, LogsQL for VictoriaLogs, LogQL for Loki), plus
  // the language of that native text. Native panels already carry the source's
  // native query — run them verbatim. Only LogchefQL goes through the
  // shared compile, exactly the multi-datasource path the explorer uses.
  // (A logsql panel used to fall through here and get compiled as LogchefQL,
  // silently breaking VictoriaLogs panels — see #119 A4.)
  async function resolveNativeQuery(
    panel: DashboardQueryPanel,
    range: ResolvedWindow,
    signal: AbortSignal
  ): Promise<{ query: string; language: PanelQueryLanguage }> {
    if (isNativeLanguage(panel.query.language)) {
      return { query: panel.query.text, language: panel.query.language };
    }
    const resp = await dashboardPanelApi.translate(
      panel.team_id,
      panel.source_id,
      {
        query: panel.query.text,
        start_time: toRfc3339(range.start),
        end_time: toRfc3339(range.end),
        timezone: range.zone,
        limit: panel.query.translate_limit,
      },
      signal
    );
    const translated = unwrap(resp);
    if (translated.valid === false) {
      throw { error_type: "ValidationError", message: translated.error?.message || "Invalid query" };
    }
    const query = translated.full_sql || translated.generated_query || translated.sql || panel.query.text;
    // The compiler reports the language it produced (SQL for ClickHouse, LogsQL
    // for VictoriaLogs); default to clickhouse-sql for older server builds.
    const language = (translated.generated_query_language as PanelQueryLanguage) || "clickhouse-sql";
    return { query, language };
  }

  async function fetchPanelFrame(
    panel: DashboardQueryPanel,
    range: ResolvedWindow,
    signal: AbortSignal,
    // Result-cache directive attached to the (cacheable) panel request bodies.
    // Undefined => caching off for this refresh; the `cache` field is omitted.
    cache?: CacheDirective
  ): Promise<PanelState> {
    const startIso = toRfc3339(range.start);
    const endIso = toRfc3339(range.end);
    const viz = panel.viz.type;
    const requestedAt = Date.now();
    const cachedUntil = ({ cacheAgeSeconds }: { cacheAgeSeconds?: number }) =>
      cache && cacheAgeSeconds !== undefined ? requestedAt + (cache.ttl_seconds - cacheAgeSeconds) * 1000 : undefined;

    if (panel.query.mode === "count") {
      const groupBy = trimDashboardGroupBy(panel.query.group_by) || undefined;
      if ((viz === "pie" || viz === "toplist") && !groupBy) {
        return { status: "error", error: "Breakdown panels require a group-by field." };
      }
      const { query: queryText, language: nativeLanguage } = await resolveNativeQuery(panel, range, signal);
      const { window, raised } = resolveInterval(panel.query.interval, range);

      // query_language is advisory today (the native endpoints interpret
      // query_text by source type) but is sent so a VictoriaLogs source runs
      // native LogsQL rather than being re-parsed as ClickHouse SQL.
      const histBody: HistogramRequestBody = {
        query_text: queryText,
        window,
        group_by: groupBy,
        start_time: startIso,
        end_time: endIso,
        timezone: range.zone,
        query_language: nativeLanguage,
        ...(cache ? { cache } : {}),
      };
      const resp = await dashboardPanelApi.histogram(panel.team_id, panel.source_id, histBody, signal);
      const data = unwrap(resp);
      const buckets = data?.data ?? [];

      const frame = countFrame(buckets, data?.granularity ?? window, !!groupBy, data?.notice, range, countAlignment(nativeLanguage));
      const offsetNotice = nativeLanguage === "logsql" ? fixedOffsetNotice(range, window) : nativeLanguage === "logql" ? utcBucketNotice(range, window) : null;
      if (offsetNotice) frame.notices.push(offsetNotice);
      return { status: buckets.length ? "success" : "empty", frame, interval: window, intervalRaised: raised, cachedUntil: cachedUntil(resp) };
    }

    // Result queries share one frame, independent of the visualization.
    const limit = clampTableLimit(panel.query.limit);
    // Native queries (ClickHouse SQL, VictoriaLogs LogsQL, Loki LogQL) run
    // verbatim through the logs/query endpoint. Only LogchefQL takes the compile
    // path below; routing a logsql panel there used to break VictoriaLogs tables (#119 A4).
    if (isNativeLanguage(panel.query.language)) {
      // The interval feeds {{__interval}}. The server ignores it in a query without the macro.
      const { window, raised } = resolveInterval(panel.query.interval, range);
      const sqlBody: SqlQueryRequestBody = {
        query_text: panel.query.text,
        limit,
        start_time: startIso,
        end_time: endIso,
        timezone: range.zone,
        interval: window,
        query_language: panel.query.language,
        ...(cache ? { cache } : {}),
      };
      const resp = await dashboardPanelApi.logsQuery(panel.team_id, panel.source_id, sqlBody, signal);
      const data = unwrap(resp);
      const rows = data?.data ?? data?.logs ?? [];
      return {
        status: rows.length ? "success" : "empty",
        // LogsQL and LogQL report no column types, and LogQL samples are strings.
        frame: resultFrame({ columns: data?.columns ?? [], rows, untyped: panel.query.language !== "clickhouse-sql", stats: data?.stats }),
        stats: data?.stats,
        interval: window,
        intervalRaised: raised,
        cachedUntil: cachedUntil(resp),
      };
    }

    // The interval is the window of a `by time` key that names none.
    const { window, raised } = resolveInterval(panel.query.interval, range);
    const resp = await dashboardPanelApi.logchefqlQuery(
      panel.team_id,
      panel.source_id,
      {
        query: panel.query.text,
        start_time: toRfc3339(range.start),
        end_time: toRfc3339(range.end),
        timezone: range.zone,
        limit,
        interval: window,
        ...(cache ? { cache } : {}),
      },
      signal
    );
    const data = unwrap(resp);
    const rows = data?.logs ?? [];
    const aggregation = data?.aggregation;
    const logsql = data?.generated_query_language === "logsql";
    // LogsQL reports no column types, except for an aggregation: the compiler wrote the query and declares them.
    const frame = resultFrame({ columns: data?.columns ?? [], rows, untyped: logsql && !aggregation, stats: data?.stats });
    return {
      status: rows.length ? "success" : "empty",
      frame: aggregation?.interval ? { ...frame, interval: aggregation.interval } : frame,
      stats: data?.stats,
      cachedUntil: cachedUntil(resp),
      ...(aggregation ? { aggregation, alignment: logsql ? "fixed-offset" : "calendar" } : {}),
      // A `by time` key without its own window ran with the panel's interval.
      ...(aggregation?.interval === window ? { interval: window, intervalRaised: raised } : {}),
    };
  }

  async function executePanel(
    panel: DashboardPanel,
    range: ResolvedWindow,
    signal: AbortSignal,
    cache?: CacheDirective
  ) {
    // Server-side redaction (B1 per-panel): a panel the viewer can't reach comes
    // back flagged `locked` with its query blanked. Render the locked state
    // directly and never fire a request — there is no query to run.
    if (panel.locked) {
      setPanelState(panel.id, { status: "locked" });
      return;
    }
    // Bail before writing "loading": a task pulled off the concurrency queue
    // after its batch was superseded must not stomp a completed panel back to
    // loading (and then never resolve because the request never fires).
    if (signal.aborted) return;
    setPanelState(panel.id, { status: "loading" });
    try {
      const result = await fetchPanelFrame(panel, range, signal, cache);
      if (signal.aborted) return;
      setPanelState(panel.id, { ...result, range, querySignature: execSignature(panel) });
    } catch (err) {
      if (signal.aborted || isAbortError(err)) return;
      const { locked, message } = classifyPanelError(err);
      setPanelState(panel.id, { status: locked ? "locked" : "error", error: message });
    }
  }

  // Cancel what runs or waits for one panel, so the result of a query that was
  // replaced is never shown.
  function abortPanel(id: string) {
    singlePanelAborts.get(id)?.abort();
    singlePanelAborts.delete(id);
    refreshRun?.queued.get(id)?.abort();
    refreshRun?.queued.delete(id);
  }

  function abortSinglePanels() {
    for (const controller of singlePanelAborts.values()) controller.abort();
    singlePanelAborts.clear();
  }

  // The panels of the tab on screen that can run. In edit mode the canvas
  // shows the draft, so these are the draft's panels: the saved ones miss
  // added or duplicated panels and run stale queries for edited ones. A panel
  // without a team and source cannot run yet.
  function activeTabPanels(): DashboardPanel[] {
    const blob = shownBlob.value;
    const tabId = activeTabId.value;
    if (!blob || tabId === null) return [];
    const placed = new Set(tabLayout(blob, tabId).map((l) => l.id));
    const panels = (blob.panels ?? []).filter((p) => placed.has(p.id));
    return state.data.value.editDraft ? panels.filter((p) => p.team_id > 0 && p.source_id > 0) : panels;
  }

  // Run panels of the tab on screen through the shared pool. A panel whose
  // tab the viewer left before its turn is dropped without a request: it has
  // no completion in this run, so it runs when its tab is shown again.
  async function runPanels(panels: DashboardPanel[], run: RefreshRun) {
    const waiting = panels.filter((panel) => !run.queued.has(panel.id));
    await Promise.all(
      waiting.map((panel) => {
        const controller = new AbortController();
        const signal = AbortSignal.any([run.signal, controller.signal]);
        run.queued.set(panel.id, controller);
        return limitPanelFetch(async () => {
          try {
            if (signal.aborted || !activeTabPanels().some((p) => p.id === panel.id)) return;
            await executePanel(panel, panelRange(panel, run.range, run.nowMs, run.effTtl), signal, run.cache);
            if (!signal.aborted) run.completed.add(panel.id);
          } finally {
            if (run.queued.get(panel.id) === controller) run.queued.delete(panel.id);
          }
        });
      }),
    );
  }

  // Show a tab. Its panels that have no result from the latest refresh run
  // now, so a tab sends its queries on first view and not before.
  function setActiveTab(tabId: string | null) {
    state.data.value.requestedTabId = tabId;
    const run = refreshRun;
    if (!run || run.signal.aborted || needsReload.value) return;
    const states = state.data.value.panelStates;
    void runPanels(activeTabPanels().filter((p) => !singlePanelAborts.has(p.id) && (!run.completed.has(p.id) || !states[p.id])), run);
  }

  // Whether the panel already shows the result the server cache would return for `run`.
  function showsCachedResult(panel: DashboardPanel, run: RefreshRun): boolean {
    const shown = state.data.value.panelStates[panel.id];
    if (panel.locked || run.effTtl === 0 || !shown?.range || !shown.cachedUntil || run.nowMs >= shown.cachedUntil) return false;
    const next = panelRange(panel, run.range, run.nowMs, run.effTtl);
    return (
      shown.range.start === next.start &&
      shown.range.end === next.end &&
      shown.range.zone === next.zone &&
      shown.querySignature === execSignature(panel)
    );
  }

  async function refreshAllPanels({ skipCached = false } = {}) {
    const dashboard = state.data.value.current;
    if (!dashboard) return;

    // Cancel any in-flight batch so a rapid time-range change doesn't leave stale
    // requests racing the new ones. A full refresh also supersedes any tracked
    // single-panel executions (add/edit re-renders).
    abortSinglePanels();
    refreshAbort?.abort();
    const controller = new AbortController();
    refreshAbort = controller;
    const signal = controller.signal;

    // Capture the clock ONCE for this refresh. Everything downstream (snap
    // bucket, moving window) anchors on this — NOT on the memoized
    // effectiveRange computed, which keys on the selection string and so
    // freezes `now` between selection changes (the frozen-now auto-refresh bug).
    const nowMs = Date.now();

    // Resolve the dashboard's effective cache TTL once for the whole refresh,
    // combining the blob value with the server's advertised policy (fail-closed
    // to 0 when the server advertises no/disabled/malformed policy).
    if (dashboard.corrupt) return;
    if (needsReload.value) {
      // A feature can change query semantics as well as rendering.
      for (const panel of dashboard.panels.panels) setPanelState(panel.id, { status: "unsupported" });
      return;
    }
    const effTtl = resolveEffectiveCacheTtl(dashboard.panels.cache_ttl_seconds, metaStore.dashboardCachePolicy);
    // Every panel request carries the directive, even with caching off: the
    // server admits it as a dashboard query instead of an explorer preview, so a
    // refresh of more panels than the preview cap does not reject itself.
    const cache: CacheDirective = { scope: "dashboard", ttl_seconds: Math.max(effTtl, 0) };

    // Compute the executed range ONCE so every panel in this refresh shares an
    // identical window — a prerequisite for cross-panel/-viewer cache collapse.
    // For a rolling relative with caching on, this snaps the window to the
    // current TTL bucket so successive refreshes within a bucket produce a
    // byte-identical query (and thus the same cache key). This MUST happen here,
    // upstream of resolveNativeQuery/translate, because ClickHouse bakes the
    // start/end timestamps into the compiled SQL — a snap applied only at
    // request time (after translation) would never reach the executed query.
    // today/yesterday (calendar) and absolute ranges pass through unsnapped;
    // when caching is off, rolling windows move with `nowMs`.
    const range = computeAppliedRange(nowMs, effTtl);
    // Publish what was actually queried for the toolbar to display.
    state.data.value.appliedRange = range;

    // Only the tab on screen runs. A hidden tab's results belong to an earlier
    // refresh: drop them, so the tab holds no frames while hidden and runs
    // with this refresh's range when it is shown.
    const run: RefreshRun = { range, nowMs, effTtl, cache, signal, queued: new Map(), completed: new Set() };
    refreshRun = run;
    const panels = activeTabPanels();
    if (skipCached) {
      for (const panel of panels) if (showsCachedResult(panel, run)) run.completed.add(panel.id);
    }
    const shown = new Set(panels.map((p) => p.id));
    state.data.value.panelStates = Object.fromEntries(
      Object.entries(state.data.value.panelStates).filter(([id]) => shown.has(id)),
    );
    await runPanels(panels.filter((p) => !run.completed.has(p.id)), run);
  }

  // Automatic refresh: unlike refreshAllPanels, it never restarts a batch that is
  // still running, skips panels whose cached result cannot have changed, and a
  // hidden browser tab sends nothing. Returns whether it ran.
  function autoRefresh(minAgeMs = 0): boolean {
    if (document.hidden || refreshRun?.queued.size) return false;
    if (Date.now() - (refreshRun?.nowMs ?? 0) < minAgeMs) return false;
    void refreshAllPanels({ skipCached: true });
    return true;
  }

  // ---- Edit mode ----------------------------------------------------------

  // Execute a single panel into panelStates (used after add/edit so the panel
  // renders immediately without a full-dashboard refresh).
  function executeSinglePanel(panel: DashboardQueryPanel) {
    // Supersede any prior in-flight execution of the SAME panel (rapid edits, a
    // running refresh) and track the controller so teardown/refresh can cancel it.
    abortPanel(panel.id);
    const controller = new AbortController();
    singlePanelAborts.set(panel.id, controller);
    const run = refreshRun;
    run?.completed.delete(panel.id);
    void executePanel(panel, panelRange(panel, effectiveRange.value, Date.now(), 0), controller.signal).finally(() => {
      if (!controller.signal.aborted) run?.completed.add(panel.id);
      if (singlePanelAborts.get(panel.id) === controller) {
        singlePanelAborts.delete(panel.id);
      }
    });
  }

  // Edit starts from a fresh read, so the draft and its revision are the latest saved version.
  async function enterEdit() {
    const shown = state.data.value.current;
    if (!shown || !canEdit.value || state.data.value.isEditing) return;
    const token = ++loadToken;
    const result = await state.callApi<Dashboard>({
      apiCall: () => dashboardsApi.get(shown.id),
      operationKey: "enterEdit",
    });
    if (token !== loadToken || !result.success || !result.data) return;
    const dashboard = result.data;
    state.data.value.current = dashboard;
    if (!canEdit.value || dashboard.corrupt) {
      state.data.value.panelStates = {};
      await refreshAllPanels();
      return;
    }
    const blob: DashboardPanels = dashboard.panels;
    // Snapshot the loaded blob; the draft is an independent clone we mutate.
    state.data.value.editSnapshotJson = stableStringify(blob);
    state.data.value.editDraft = cloneBlob(blob);
    state.data.value.editName = dashboard.name;
    state.data.value.editDescription = dashboard.description ?? "";
    state.data.value.previewState = null;
    state.data.value.isEditing = true;
    // Pin the dashboard this draft belongs to, and the version we branched from,
    // for the save-time identity guard (#119 A1) and concurrency check (A3).
    editDashboardId = dashboard.id;
    editBaseRevision = dashboard.revision;
    if (dashboard.revision !== shown.revision) {
      applyDefaultTimeRange(dashboard);
      state.data.value.panelStates = {};
      await refreshAllPanels();
    }
  }

  // Leaves edit mode and drops the draft and its identity/concurrency baselines.
  function resetEdit() {
    state.data.value.isEditing = false;
    state.data.value.editDraft = null;
    state.data.value.editSnapshotJson = null;
    state.data.value.previewState = null;
    editDashboardId = null;
    editBaseRevision = null;
    editConflicted = false;
  }

  // Drops the draft. current.panels was never mutated, so the view reverts to the
  // last-loaded state, unless a refused save showed that state is stale.
  async function cancelEdit(): Promise<DashboardResult> {
    const reloadId = editConflicted ? editDashboardId : null;
    if (reloadId !== null) return await loadDashboard(reloadId, { discardDraft: true });
    abortPreview();
    abortSinglePanels();
    const current = state.data.value.current;
    const draft = state.data.value.editDraft;
    if (current && !current.corrupt && draft) {
      const editedById = new Map(draft.panels.map((panel) => [panel.id, panel]));
      for (const saved of current.panels.panels) {
        const edited = editedById.get(saved.id);
        if (!saved.locked && edited && !edited.locked &&
          execSignature(saved) !== execSignature(edited)) {
          abortPanel(saved.id);
          delete state.data.value.panelStates[saved.id];
          refreshRun?.completed.delete(saved.id);
        }
      }
    }
    resetEdit();
    setActiveTab(state.data.value.requestedTabId);
    return { success: true };
  }

  // Reads the dashboard being edited without touching current or the draft.
  async function fetchLatest(): Promise<DashboardResult> {
    const id = editDashboardId ?? state.data.value.current?.id;
    if (id === undefined) return refused("Nothing to save");
    return await state.callApi<Dashboard>({
      apiCall: () => dashboardsApi.get(id),
      operationKey: "fetchLatestDashboard",
    });
  }

  async function saveDraftAsCopy(name: string): Promise<DashboardResult> {
    const draft = state.data.value.editDraft;
    if (!draft) return refused("Nothing to save");
    const result = await createDashboard({
      name,
      description: state.data.value.editDescription.trim(),
      panels: draft,
    });
    if (result.success) {
      abortPreview();
      abortSinglePanels();
      resetEdit();
    }
    return result;
  }

  function setDraft(next: DashboardPanels) {
    state.data.value.editDraft = next;
  }

  function setDraftName(name: string) {
    state.data.value.editName = name;
  }

  function setDraftDescription(description: string) {
    state.data.value.editDescription = description;
  }

  // Set the draft's per-dashboard cache TTL (seconds). 0 = off. Persisted in the
  // panels blob on save; no reflow needed since layout is unaffected.
  function setDraftCacheTtl(seconds: number) {
    const draft = state.data.value.editDraft;
    if (!draft) return;
    setDraft({ ...draft, cache_ttl_seconds: seconds });
  }

  // Set (or clear, with null) the range the dashboard opens with. A new default
  // is also applied now, so the canvas shows what viewers will see.
  function setDraftDefaultTimeRange(relative: string | null) {
    const draft = state.data.value.editDraft;
    if (!draft) return;
    const { default_time_range: _previous, ...rest } = draft;
    setDraft(relative ? { ...rest, default_time_range: relative } : rest);
    const window = relative ? relativeWindow(relative) : null;
    if (window) setWindow(window);
  }

  // Re-pack the tab that places a panel, so its grid stays top-left-first with
  // no overlaps after a structural edit. Other tabs keep their layouts.
  function reflowPanelTab(blob: DashboardPanels, panelId: string): DashboardPanels {
    const tabId = panelTabId(blob, panelId);
    return tabId === undefined ? blob : reflowTab(blob, tabId);
  }

  // Add or replace a panel in the draft (by id), then reflow its tab. A new
  // panel joins the tab on screen in the next free slot at the default size.
  function upsertDraftPanel(panel: DashboardQueryPanel) {
    const draft = state.data.value.editDraft;
    const tabId = activeTabId.value;
    if (!draft || tabId === null) return;
    const idx = draft.panels.findIndex((p) => p.id === panel.id);
    if (idx >= 0) {
      const panels = [...draft.panels];
      panels[idx] = panel;
      setDraft(reflowPanelTab({ ...draft, panels }, panel.id));
    } else {
      setDraft(addPanelToTab(draft, tabId, panel));
    }
    executeSinglePanel(panel);
  }

  // Patch one draft panel (by id), then reflow. This is the ONLY way the panel
  // builder drawer mutates a panel; there is no detached local copy.
  function updateDraftPanel(id: string, patch: DraftPanelPatch) {
    const draft = state.data.value.editDraft;
    if (!draft) return;
    const idx = draft.panels.findIndex((p) => p.id === id);
    if (idx < 0) return;
    const current = draft.panels[idx];
    if (current.locked) return;
    const { query: queryPatch, viz, ...rest } = patch;
    const merged: DashboardQueryPanel = {
      ...current,
      ...rest,
      query: queryPatch ? withoutUndefined({ ...current.query, ...queryPatch }) : current.query,
      viz: viz ?? current.viz,
    };
    replaceDraftPanel(idx, current, merged);
  }

  // Re-shape a draft panel for another builder kind (chart, stat, breakdown
  // or table), dropping the fields the new kind does not use.
  function switchDraftPanelKind(id: string, kind: PanelBuilderKind) {
    const draft = state.data.value.editDraft;
    if (!draft) return;
    const idx = draft.panels.findIndex((p) => p.id === id);
    if (idx < 0) return;
    const current = draft.panels[idx];
    if (current.locked) return;
    replaceDraftPanel(idx, current, switchPanelKind(current, kind));
  }

  function replaceDraftPanel(idx: number, current: DashboardQueryPanel, merged: DashboardQueryPanel) {
    const draft = state.data.value.editDraft;
    if (!draft) return;
    const panels = [...draft.panels];
    panels[idx] = merged;
    setDraft(reflowPanelTab({ ...draft, panels }, merged.id));

    // If anything that affects the executed query/result changed (e.g. a
    // stat→table type switch, a new query/source/limit), the cached panelState
    // is now stale — a stat value would render blank under a table view. Drop
    // it, then re-run the panel so the edit canvas reflects the new config.
    if (execSignature(current) !== execSignature(merged)) {
      const { [merged.id]: _stale, ...rest } = state.data.value.panelStates;
      state.data.value.panelStates = rest;
      abortPanel(merged.id);
      if (merged.team_id > 0 && merged.source_id > 0) {
        executeSinglePanel(merged);
      }
    }
  }

  // Create-on-canvas: push a bare panel shell into the draft immediately (so the
  // canvas of the tab on screen reflects it at the next free slot, at the
  // default size) and return its id. The caller opens the builder drawer on
  // that id; the panel query never executes until team_id + source_id are set
  // (the drawer gates preview on that, and saveEdit validates it before the
  // round-trip).
  function createDraftShell(): string | null {
    const draft = state.data.value.editDraft;
    const tabId = activeTabId.value;
    if (!draft || tabId === null) return null;
    const id = newPanelId();
    setDraft(addPanelToTab(draft, tabId, newQueryPanel(id, "New panel")));
    return id;
  }

  // Insert a copy of a draft panel right after the original, in the same tab
  // and at the same size, and return the copy's id. A finished result is
  // reused, so the canvas shows the copy without running the query again;
  // otherwise the copy runs its own.
  function duplicateDraftPanel(id: string, title: string): string | null {
    const draft = state.data.value.editDraft;
    if (!draft || draft.panels.length >= MAX_DASHBOARD_PANELS) return null;
    const idx = draft.panels.findIndex((p) => p.id === id);
    const tabId = panelTabId(draft, id);
    if (idx < 0 || tabId === undefined) return null;
    const original = draft.panels[idx];
    if (original.locked) return null;
    const copyId = newPanelId();
    const copy: DashboardQueryPanel = { ...JSON.parse(JSON.stringify(original)), id: copyId, title };
    const panels = [...draft.panels];
    panels.splice(idx + 1, 0, copy);
    const layout = tabLayout(draft, tabId);
    const size = layout.find((l) => l.id === id);
    if (!size) return null;
    const next = [...layout, { id: copyId, x: 0, y: 0, w: size.w, h: size.h }];
    setDraft(reflowTab(withTabLayout({ ...draft, panels }, tabId, next), tabId));
    const result = state.data.value.panelStates[id];
    if (result && FINISHED_PANEL_STATUSES.has(result.status)) {
      setPanelState(copyId, result);
      if (refreshRun?.completed.has(id)) refreshRun.completed.add(copyId);
    } else if (copy.team_id > 0 && copy.source_id > 0) {
      executeSinglePanel(copy);
    }
    return copyId;
  }

  function removeDraftPanel(id: string) {
    const draft = state.data.value.editDraft;
    const tabId = draft ? panelTabId(draft, id) : undefined;
    if (!draft || tabId === undefined) return;
    const panels = draft.panels.filter((p) => p.id !== id);
    const layout = tabLayout(draft, tabId).filter((l) => l.id !== id);
    setDraft(reflowTab(withTabLayout({ ...draft, panels }, tabId, layout), tabId));
  }

  function resizeDraftPanel(id: string, w: number, h: number) {
    const draft = state.data.value.editDraft;
    const tabId = draft ? panelTabId(draft, id) : undefined;
    if (!draft || tabId === undefined) return;
    const layout = tabLayout(draft, tabId).map((l) => (l.id === id ? { ...l, w, h } : l));
    setDraft(reflowTab(withTabLayout(draft, tabId, layout), tabId));
  }

  // Reorder the panels of the tab on screen to match `orderedIds` (drag-and-drop
  // result), then reflow that tab. A tab's order is the order of its panels in
  // the panel list, so the tab's panels move to the front in the new order and
  // the panels of the other tabs follow in the order they had.
  function reorderDraftPanels(orderedIds: string[]) {
    const draft = state.data.value.editDraft;
    const tabId = activeTabId.value;
    if (!draft || tabId === null) return;
    const byId = new Map(draft.panels.map((p) => [p.id, p]));
    const reordered: DashboardPanel[] = [];
    for (const id of orderedIds) {
      const p = byId.get(id);
      if (p) {
        reordered.push(p);
        byId.delete(id);
      }
    }
    for (const leftover of byId.values()) reordered.push(leftover);
    setDraft(reflowTab({ ...draft, panels: reordered }, tabId));
  }

  // ---- Tabs (edit mode) ---------------------------------------------------

  // Append an empty tab, show it and return its id. Null when the title is
  // not 1 to 60 characters or the dashboard already has the most tabs.
  function addDraftTab(title: string): string | null {
    const draft = state.data.value.editDraft;
    const stored = validTabTitle(title);
    if (!draft || stored === null || draft.tabs.length >= MAX_DASHBOARD_TABS) return null;
    const id = newTabId(new Set(draft.tabs.map((tab) => tab.id)));
    setDraft({ ...draft, tabs: [...draft.tabs, { id, title: stored, layout: [] }] });
    setActiveTab(id);
    return id;
  }

  function renameDraftTab(tabId: string, title: string): boolean {
    const draft = state.data.value.editDraft;
    const stored = validTabTitle(title);
    if (!draft || stored === null) return false;
    setDraft({ ...draft, tabs: draft.tabs.map((tab) => (tab.id === tabId ? { ...tab, title: stored } : tab)) });
    return true;
  }

  function moveDraftTab(tabId: string, toIndex: number) {
    const draft = state.data.value.editDraft;
    if (!draft) return;
    const from = draft.tabs.findIndex((tab) => tab.id === tabId);
    if (from < 0) return;
    // Pin the tab on screen. With no tab requested it is the first one, and
    // the move can put another tab first.
    state.data.value.requestedTabId = activeTabId.value;
    setDraft({ ...draft, tabs: moveItem(draft.tabs, from, toIndex) });
  }

  // Delete a tab and the panels it places. A dashboard keeps at least one
  // tab. When the deleted tab was on screen, the tab that took its position
  // is shown, or the last tab.
  function removeDraftTab(tabId: string) {
    const draft = state.data.value.editDraft;
    if (!draft || draft.tabs.length <= 1) return;
    const index = draft.tabs.findIndex((tab) => tab.id === tabId);
    if (index < 0) return;
    const wasActive = activeTabId.value === tabId;
    const next = removeTab(draft, tabId);
    setDraft(next);
    if (wasActive) setActiveTab(next.tabs[Math.min(index, next.tabs.length - 1)].id);
  }

  // Move a panel to another tab, at its size and with the result it has.
  function moveDraftPanelToTab(panelId: string, tabId: string) {
    const draft = state.data.value.editDraft;
    if (!draft) return;
    setDraft(movePanelToTab(draft, panelId, tabId));
  }

  // `revision` overrides the edit baseline when the user chooses to overwrite a newer save.
  async function saveEdit({ revision }: { revision?: number } = {}): Promise<DashboardResult> {
    const dashboard = state.data.value.current;
    const draft = state.data.value.editDraft;
    if (!dashboard || !draft || editBaseRevision === null) {
      return refused("Nothing to save");
    }
    // Identity guard (#119 A1): the draft belongs to whichever dashboard was
    // open when edit started. If `current` has since switched (e.g. a param
    // navigation that didn't clear the draft), refuse rather than PUT one
    // dashboard's panels onto another's id.
    if (editDashboardId !== null && dashboard.id !== editDashboardId) {
      return refused(
        "The dashboard changed while you were editing. Your unsaved changes were not saved — re-open the original dashboard to edit it.",
      );
    }
    // Mirror the server-side validation with a friendly, inline message; the
    // server 400 remains the authoritative backstop.
    const name = state.data.value.editName.trim();
    if (!name) {
      return refused("Dashboard name is required");
    }
    const validationError = validatePanelsBlob(draft);
    if (validationError) {
      return refused(validationError);
    }
    const body: UpdateDashboardRequest = {
      name,
      description: state.data.value.editDescription.trim(),
      panels: draft,
      revision: revision ?? editBaseRevision,
    };
    const result = await state.callApi<Dashboard>({
      apiCall: () => dashboardsApi.update(dashboard.id, body),
      operationKey: "saveDashboard",
      showToast: false,
      onSuccess: (data) => {
        // Adopt the saved blob as the live dashboard and re-render. The list
        // page refetches its summaries when it mounts.
        if (data) {
          state.data.value.current = data;
        } else {
          state.data.value.current = {
            ...dashboard,
            name: body.name,
            description: body.description,
            corrupt: false,
            panels: cloneBlob(draft),
          };
        }
        resetEdit();
      },
    });
    if (result.success) {
      state.data.value.panelStates = {};
      await refreshAllPanels();
    } else if (result.error?.error_type === "ConflictError") {
      editConflicted = true;
    }
    return result;
  }

  // Run a panel's query through the SAME execution path live panels use, storing
  // the result in `previewState` for the editor's Preview pane.
  async function previewPanel(panel: DashboardQueryPanel) {
    previewAbort?.abort();
    const controller = new AbortController();
    previewAbort = controller;
    const signal = controller.signal;
    const querySignature = execSignature(panel);
    state.data.value.previewState = { status: "loading" };
    try {
      const range = panelRange(panel, effectiveRange.value, Date.now(), 0);
      const result = await fetchPanelFrame(panel, range, signal);
      if (signal.aborted) return;
      if (result.frame) markRaw(result.frame);
      state.data.value.previewState = { ...result, range, querySignature };
    } catch (err) {
      if (signal.aborted || isAbortError(err)) return;
      const { locked, message } = classifyPanelError(err);
      state.data.value.previewState = { status: locked ? "locked" : "error", error: message };
    }
  }

  function clearPreview() {
    abortPreview();
    state.data.value.previewState = null;
  }

  // Abort an in-flight preview WITHOUT clearing the shown result, so a debounced
  // re-preview can't have a stale request resolve into previewState during the
  // debounce window; the last result stays visible until the new one lands.
  function abortPreview() {
    previewAbort?.abort();
    previewAbort = null;
  }

  function clearCurrent() {
    // Bump the load token so any in-flight/late loadDashboard GET is discarded
    // rather than repopulating the store after we've navigated away.
    loadToken++;
    if (refreshCoalesceTimer !== null) {
      clearTimeout(refreshCoalesceTimer);
      refreshCoalesceTimer = null;
    }
    abortSinglePanels();
    refreshAbort?.abort();
    refreshAbort = null;
    refreshRun = null;
    abortPreview();
    state.data.value.current = null;
    state.data.value.panelStates = {};
    state.data.value.requestedTabId = null;
    state.data.value.appliedRange = null;
    resetEdit();
  }

  return {
    // base passthrough
    isLoading: state.isLoading,
    isLoadingOperation: state.isLoadingOperation,
    error: state.error,

    // state
    dashboards,
    current,
    panelStates,
    window: timeWindow,
    appliedRange,
    refreshIntervalMs,
    effectiveRange,
    activeTabId,

    // edit state
    isEditing,
    editDraft,
    editName,
    editDescription,
    previewState,
    canEdit,
    needsReload,
    isDirty,

    // getters
    getPanelState,

    // crud
    fetchDashboards,
    loadDashboard,
    createDashboard,
    deleteDashboard,

    // time + refresh
    setWindow,
    setRefreshInterval,
    refreshAllPanels,
    autoRefresh,
    setActiveTab,
    clearCurrent,

    // edit mode
    enterEdit,
    cancelEdit,
    saveEdit,
    fetchLatest,
    saveDraftAsCopy,
    setDraftName,
    setDraftDescription,
    upsertDraftPanel,
    updateDraftPanel,
    switchDraftPanelKind,
    setDraftCacheTtl,
    setDraftDefaultTimeRange,
    createDraftShell,
    duplicateDraftPanel,
    removeDraftPanel,
    resizeDraftPanel,
    reorderDraftPanels,
    addDraftTab,
    renameDraftTab,
    moveDraftTab,
    removeDraftTab,
    moveDraftPanelToTab,
    previewPanel,
    clearPreview,
    abortPreview,
  };
});
