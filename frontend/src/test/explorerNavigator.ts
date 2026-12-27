// Shared harness for the useExplorerNavigator test files: a real router,
// history and stores, with only the HTTP API boundaries stubbed.
import { afterEach, expect, vi } from "vitest";
import { createApp, defineComponent, h, KeepAlive, nextTick, type VNode } from "vue";
import { createPinia, disposePinia, setActivePinia } from "pinia";
import { createMemoryHistory, createRouter, RouterView } from "vue-router";
import { teamsApi, type UserTeamMembership } from "@/api/teams";
import { authApi } from "@/api/auth";
import { metaApi } from "@/api/meta";
import { alertsApi } from "@/api/alerts";
import { dashboardsApi } from "@/api/dashboards";
import { collectionsApi } from "@/api/collections";
import { usePaletteHost } from "@/components/command-palette/usePaletteHost";
import { useAuthStore } from "@/stores/auth";
import { sourcesApi, type Source } from "@/api/sources";
import { logchefqlApi } from "@/api/logchefql";
import { exploreApi, type QueryParams } from "@/api/explore";
import { savedQueriesApi } from "@/api/savedQueries";
import { savedViewsApi, type SavedViewList } from "@/api/savedViews";
import { streamWindowedQuery, type WindowedEvent, type WindowedRequest } from "@/api/windowed";
import { useMetaStore } from "@/stores/meta";
import { useExploreStore } from "@/stores/explore";
import { useExploreRuns } from "@/stores/exploreRuns";
import { epochMs, parseZoneId, sqlTimeCondition } from "@/utils/timeWindow";
import { exploreWindowQuery } from "@/utils/alertExplore";
import { contextRouterGuard } from "@/router/contextGuard";
import { setForbiddenHandler } from "@/api/config";
import { i18n } from "@/i18n";
import { toast } from "vue-sonner";
import { useExplorerNavigator } from "@/composables/useExplorerNavigator";
import { useQuery } from "@/composables/useQuery";
import { useSavedQueries } from "@/composables/useSavedQueries";

export const ok = <T>(data: T) => Promise.resolve({ status: "success" as const, data });
const noViews: SavedViewList = { views: [], default_view_id: null };
let savedViewList: SavedViewList = noViews;
export const setSavedViewList = (list: SavedViewList) => { savedViewList = list; };
export const team: UserTeamMembership = { id: 1, name: "payments", description: "", created_at: "", updated_at: "", member_count: 1, role: "member" };
export const source: Source = {
  id: 3,
  name: "checkout-logs",
  _meta_is_auto_created: false,
  source_type: "clickhouse",
  _meta_ts_field: "timestamp",
  connection: { host: "", database: "logs", table_name: "checkout" },
  ttl_days: 30,
  created_at: "",
  updated_at: "",
  is_connected: true,
};
export const otherSource: Source = { ...source, id: 4, name: "cart-logs", connection: { host: "", database: "logs", table_name: "cart" } };
export const sqlOnlySource: Source = { ...source, id: 5, name: "audit-logs", query_languages: ["clickhouse-sql"] };
export const otherTeam: UserTeamMembership = { ...team, id: 2, name: "search" };
export const otherTeamSource: Source = { ...source, id: 7, name: "search-logs" };
export const offlineSource: Source = { ...source, id: 6, name: "legacy-search-logs", is_connected: false };
export const windowedSource: Source = {
  ...source, id: 8, name: "edge-logs", source_type: "victorialogs", _meta_ts_field: "_time",
  connection: { base_url: "http://logs.test", optimizer: { enabled: true, histogram_enabled: false } },
};

export const sourceById = (id: number) => [source, otherSource, sqlOnlySource, otherTeamSource, offlineSource, windowedSource].find((s) => s.id === id) ?? source;
export const sourcesOfTeam = (teamId: number) => (teamId === otherTeam.id ? [otherTeamSource] : [source, otherSource, sqlOnlySource, windowedSource]);

export const savedOnOtherSource = {
  id: 42, source_id: otherSource.id, resolved_team_id: team.id, name: "cart errors", description: "",
  query_language: "logchefql", editor_mode: "builder", created_at: "", updated_at: "",
};
export const savedContent = (content: string) =>
  JSON.stringify({ version: 1, sourceId: otherSource.id, timeRange: { relative: "1h" }, limit: 50, content });
export const shareOnOtherSource = {
  token: "tok", share_url: "", team_id: team.id, source_id: otherSource.id, expires_at: "", created_at: "", created_by: 1,
  payload: { version: 2, mode: "logchefql", query: 'shared="yes"', limit: 50, time_range: { relative: "1h" } },
};
export const shareForm = { token: "tok2", share_url: "http://logchef.test/share/tok2" };
export const saveForm = {
  name: "cart errors", description: "", source_id: source.id, created_from_team_id: team.id, query_language: "logchefql" as const,
  editor_mode: "builder" as const, query_content: JSON.stringify({ version: 1, sourceId: source.id, limit: 100, content: 'saved="yes"' }),
};
export const savedFromForm = { ...savedOnOtherSource, id: 77, source_id: source.id, query_content: saveForm.query_content };
export const noLogs = { logs: [], columns: [], stats: { execution_time_ms: 1, rows_read: 0, bytes_read: 0 }, generated_sql: "SELECT 1" };
export const listFailure = { status: "error", message: "Sources are unavailable", error_type: "ServerError" };

// A request that stays open until its signal aborts, as a canceled request does.
export const untilAborted = (signal?: AbortSignal) =>
  new Promise<never>((_resolve, reject) => signal?.addEventListener("abort", () => reject(new DOMException("Request canceled", "AbortError")), { once: true }));

// Streams each windowed search as `respond` returns it. A stream without an end event stays open until it is aborted.
export const searchWindows = [
  { index: 0, start: "2026-09-01T00:01:00Z", end: "2026-09-01T00:02:00Z" },
  { index: 1, start: "2026-09-01T00:00:00Z", end: "2026-09-01T00:01:00Z" },
];
export function streamWindows(respond: (request: WindowedRequest) => WindowedEvent[]) {
  vi.mocked(streamWindowedQuery).mockImplementation(async (_teamId, _sourceId, request, signal, onEvent) => {
    await Promise.resolve();
    const events = request.count ? [{ type: "end" as const, complete: true }] : respond(request);
    for (const event of events) onEvent(event);
    if (events.at(-1)?.type !== "end") await untilAborted(signal);
  });
}
export const windowRows = (window: (typeof searchWindows)[number], message: string, cursor?: string): WindowedEvent => (
  { type: "rows", window, status: "complete", logs: [{ _time: window.start, _msg: message }], cursor, complete: false }
);

export function deferred() {
  let release: () => void = () => {};
  const done = new Promise<void>((resolve) => { release = resolve; });
  return { done, release };
}

// Two evidence chips, as Ask Chef pushes them, with whole-second instants.
export const evidenceA = exploreWindowQuery({ teamId: 1, sourceId: 3, start: Date.UTC(2026, 9, 19, 4), end: Date.UTC(2026, 9, 19, 5), query: 'level="error"' });
export const evidenceB = exploreWindowQuery({ teamId: 1, sourceId: 3, start: Date.UTC(2026, 9, 18, 9), end: Date.UTC(2026, 9, 18, 10), query: 'service="cart"' });
export const evidenceOther = exploreWindowQuery({ teamId: 1, sourceId: 4, start: Date.UTC(2026, 9, 19, 6), end: Date.UTC(2026, 9, 19, 7), query: 'status=500' });

// Call inside a describe block: registers the cleanup and returns the helpers.
export function useExplorerNavigatorSuite() {
  let unmount: (() => void) | undefined;
  let scrollDescriptor: PropertyDescriptor | undefined;
  let addedScrollShim = false;

  afterEach(() => {
    unmount?.();
    unmount = undefined;
    if (addedScrollShim) {
      if (scrollDescriptor) Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', scrollDescriptor);
      else Reflect.deleteProperty(HTMLElement.prototype, 'scrollIntoView');
      addedScrollShim = false;
    }
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    localStorage.clear();
    savedViewList = noViews;
    i18n.global.locale.value = "en";
  });

  // `stub` replaces API stubs before Explorer reads its first location.
  async function mountExplorer(location: Record<string, string> | string = { team: "1", source: "3" }, stub?: () => void, role: "admin" | "member" = "member") {
    const toastError = vi.spyOn(toast, "error").mockReturnValue(0);
    vi.spyOn(teamsApi, "getTeam").mockImplementation(id => ok({ ...team, id, created_by: "1" }));
    vi.spyOn(teamsApi, "listUserTeams").mockReturnValue(ok([team, otherTeam]) as never);
    vi.spyOn(sourcesApi, "listTeamSources").mockImplementation((teamId: number) => ok(sourcesOfTeam(teamId)) as never);
    vi.spyOn(sourcesApi, "getTeamSource").mockImplementation(
      (_teamId: number, sourceId: number) => ok(sourceById(sourceId)) as never,
    );
    vi.spyOn(savedViewsApi, "list").mockImplementation(() => ok(savedViewList) as never);
    const query = vi.spyOn(logchefqlApi, "query").mockReturnValue(ok(noLogs) as never);
    vi.spyOn(logchefqlApi, "validate").mockReturnValue(ok({ valid: true }) as never);
    vi.spyOn(exploreApi, "getHistogramData").mockReturnValue(ok({ data: [], granularity: "1m" }) as never);

    // A conflicting draft for the same team and source.
    if (localStorage.getItem("logchef.explore.draft.1.3") === null) {
      localStorage.setItem(
        "logchef.explore.draft.1.3",
        JSON.stringify({ version: 1, mode: "logchefql", nativeQuery: "", logchefqlCode: 'draft="yes"', limit: 100, relativeTime: "7d", absoluteStart: null, absoluteEnd: null, timezone: null, variables: [] }),
      );
    }

    stub?.();

    const pinia = createPinia();
    setActivePinia(pinia);
    vi.spyOn(metaApi, "getMeta").mockReturnValue(ok({ version: "test" }) as never);
    vi.spyOn(authApi, "getSession").mockReturnValue(ok({
      user: { id: "1", email: "owner@example.com", full_name: "Owner", role, status: "active", account_type: "human", created_at: "", updated_at: "" },
      session: null,
    }) as never);
    await useAuthStore().initialize();
    // App.vue creates the explore store before the first navigation.
    const store = useExploreStore();
    const runs = useExploreRuns();
    let nav: ReturnType<typeof useExplorerNavigator> | undefined;
    let saved: ReturnType<typeof useSavedQueries> | undefined;
    let editor: ReturnType<typeof useQuery> | undefined;
    const Explorer = defineComponent({
      setup() {
        editor = useQuery();
        nav = useExplorerNavigator();
        saved = useSavedQueries();
        return () => null;
      },
    });
    // Like the app's logs layout: other logs pages keep Explorer alive, pages outside it unmount it.
    const Logs = defineComponent({
      render: () => h(RouterView, null, { default: ({ Component }: { Component?: VNode }) => h(KeepAlive, null, { default: () => Component }) }),
    });
    const routes = [{ path: "/admin", component: { render: () => null } }, { path: "/forbidden", name: "Forbidden", component: { render: () => null } }, { path: "/logs", component: Logs, children: [{ path: "explore", name: "LogExplorer", component: Explorer }, { path: "library", component: { render: () => null } }] }];
    const router = createRouter({ history: createMemoryHistory(), routes });
    const forbidden = vi.fn(() => { void router.push({ name: "Forbidden" }); });
    setForbiddenHandler(forbidden);
    router.beforeEach(contextRouterGuard);
    await router.push(typeof location === 'string' ? location : { path: "/logs/explore", query: location });
    let host: ReturnType<typeof usePaletteHost> | undefined;
    const app = createApp({ setup() {
      const palette = usePaletteHost();
      host = palette;
      return () => h('div', [h(RouterView), palette.component.value ? h(palette.component.value, { open: palette.state.value.kind === 'open', cancellation: palette.cancellation.value, onClose: () => palette.close() }) : null]);
    } }).use(pinia).use(router).use(i18n);
    app.mount(document.createElement("div"));
    unmount = () => { app.unmount(); disposePinia(pinia); };
    const opened = nav;
    const shownEditor = editor;
    if (!opened || !saved || !shownEditor || !host) throw new Error("explorer did not mount");
    await vi.waitFor(() => expect(opened.status.value !== "loading" || router.currentRoute.value.name === "Forbidden").toBe(true));
    // What Explorer's query error banner shows.
    const banner = () => runs.error ?? store.error?.message ?? null;
    // Whether the editor shows Cancel and Esc stops the query.
    const isRunning = () => runs.isRunning;
    // The rows the results table shows.
    const rows = () => runs.results?.rows ?? [];
    return { router, store, query, forbidden, toastError, nav: opened, saved, editor: shownEditor, banner, isRunning, rows, pinia, host };
  }

  // Lets late responses and validations land.
  const flush = () => new Promise((resolve) => setImmediate(resolve));

  async function settle() {
    await vi.waitFor(() => expect(useExploreRuns().isRunning).toBe(false));
    await flush();
  }

  async function enablePalette() {
    scrollDescriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'scrollIntoView');
    Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', { value: vi.fn(), configurable: true });
    addedScrollShim = true;
    useMetaStore().clearState();
    vi.mocked(metaApi.getMeta).mockResolvedValue({ status: 'success', data: { version: 'test', http_server_timeout: '5s', max_query_limit: 100, ask_chef_enabled: true, alerts_enabled: true } });
    await useMetaStore().loadMeta();
    vi.spyOn(savedQueriesApi, 'list').mockResolvedValue({ status: 'success', data: [] });
    vi.spyOn(dashboardsApi, 'list').mockResolvedValue({ status: 'success', data: [] });
    vi.spyOn(collectionsApi, 'list').mockResolvedValue({ status: 'success', data: [] });
    vi.spyOn(teamsApi, 'listTeamSources').mockImplementation(teamId => ok(sourcesOfTeam(teamId)));
    vi.spyOn(alertsApi, 'list').mockResolvedValue({ status: 'success', data: [] });
  }

  async function paletteInput(text: string): Promise<HTMLInputElement> {
    await vi.waitFor(() => expect(document.querySelector('[role="combobox"]')).not.toBeNull());
    const input = document.querySelector<HTMLInputElement>('[role="combobox"]');
    if (!input) throw new Error('palette input missing');
    input.value = text;
    input.setSelectionRange(text.length, text.length);
    input.dispatchEvent(new Event('input', { bubbles: true }));
    await nextTick();
    return input;
  }

  function captureChefTurns(): unknown[] {
    const sent: unknown[] = [];
    vi.stubGlobal('fetch', vi.fn((_url: string, init: RequestInit) => {
      sent.push(JSON.parse(String(init.body)));
      return Promise.resolve(new Response('event: done\ndata: {"stop_reason":"end","tool_calls":0,"input_tokens":0,"output_tokens":0,"duration_ms":1}\n\n'));
    }));
    return sent;
  }

  function unmountExplorer() {
    unmount?.();
    unmount = undefined;
  }

  function savedView(id: number, name: string, defaults: { filter?: string; time_range?: string; group_by?: string } = {}) {
    return {
      id, source_id: 3, scope: "personal" as const, name, description: "",
      definition: { version: 1 as const, columns: [{ name: "msg" }], ...defaults },
      is_default: false, managed: false, revision: 1, created_at: "", updated_at: "", can_edit: true, can_set_default: true,
    };
  }

  function expectOpen(
    router: ReturnType<typeof createRouter>,
    store: ReturnType<typeof useExploreStore>,
    query: ReturnType<typeof vi.spyOn>,
    evidence: Record<string, string>,
  ) {
    expect(router.currentRoute.value.query).toMatchObject({ q: evidence.q, mode: "logchefql", start: evidence.start, end: evidence.end });
    expect(store.logchefqlCode).toBe(evidence.q);
    expect(store.urlQueryParameters).toMatchObject({ q: evidence.q, start: evidence.start, end: evidence.end });
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: evidence.q });
  }

  // Each navigation runs exactly one query, and nothing aborts it.
  async function expectOneRun(query: ReturnType<typeof vi.spyOn>, navigate: () => Promise<unknown>) {
    const before = query.mock.calls.length;
    await navigate();
    await settle();
    const calls = query.mock.calls.slice(before);
    expect(calls).toHaveLength(1);
    expect((calls[0][3] as { signal: AbortSignal }).signal.aborted).toBe(false);
  }

  async function expectNoRun(query: ReturnType<typeof vi.spyOn>, navigate: () => Promise<unknown>) {
    const before = query.mock.calls.length;
    await navigate();
    await settle();
    expect(query.mock.calls.length).toBe(before);
  }

  // Runs a navigation race, then runs out the timers, so a late superseded
  // navigation would show up here.
  async function raceAndOutwait(
    query: ReturnType<typeof vi.spyOn>,
    race: () => Promise<unknown>,
    expectRuns = expectOneRun,
  ) {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      await expectRuns(query, race);
      const before = query.mock.calls.length;
      await vi.advanceTimersByTimeAsync(6000);
      await settle();
      expect(query.mock.calls.length).toBe(before);
    } finally {
      vi.useRealTimers();
    }
  }

  // Explorer opens evidence A, whose run shows one row.
  const openWithRows = () => mountExplorer(evidenceA, () => {
    vi.mocked(logchefqlApi.query).mockReturnValueOnce(ok({ ...noLogs, logs: [{ msg: "A" }] }) as never);
  });

  // What Explorer's Share and Save buttons do once their API call returns.
  type Mounted = Awaited<ReturnType<typeof mountExplorer>>;
  const share = ({ store, nav }: Mounted) => nav.recordAfter(() => store.createQueryShare(), store.markShare);
  const save = ({ store, nav, saved }: Mounted) => nav.recordAfter(() => saved.handleSaveQuery({ ...saveForm, query_content: JSON.stringify({ version: 1, sourceId: store.sourceId, limit: store.limit, content: store.logchefqlCode }) }), store.markSavedQuery);
  const stubShareAndSave = () => [
    vi.spyOn(exploreApi, "createQueryShare").mockReturnValue(ok(shareForm) as never),
    vi.spyOn(savedQueriesApi, "create").mockImplementation(data => ok({ ...savedFromForm, ...data }) as never),
    vi.spyOn(savedQueriesApi, "list").mockReturnValue(ok([]) as never),
  ];

  // The literal bounds of the SQL sent equal the window the request names, which spans `span` and ends at `end`.
  // vi.waitFor advances the fake clock, so a window resolved while Explorer mounts has no exact end.
  function expectSqlWindow(request: QueryParams | undefined, span: number, end?: number) {
    const zone = parseZoneId(request?.timezone ?? "");
    if (!request || !zone) throw new Error("no native request was sent");
    const window = { start: epochMs(Date.parse(request.start_time ?? "")), end: epochMs(Date.parse(request.end_time ?? "")), zone };
    expect(window.end - window.start).toBe(span);
    if (end !== undefined) expect(window.end).toBe(end);
    expect(request.query_text).toContain(sqlTimeCondition("timestamp", window));
  }

  const idleStart = Date.UTC(2026, 9, 21, 9);
  const idle = 30 * 60_000;

  return {
    mountExplorer, unmountExplorer, flush, settle, enablePalette, paletteInput, captureChefTurns, savedView, expectOpen, expectOneRun, expectNoRun, raceAndOutwait, openWithRows, share, save, stubShareAndSave, expectSqlWindow, idleStart, idle,
  };
}
