import { describe, expect, it, vi } from "vitest";
import { nextTick } from "vue";
import { teamsApi } from "@/api/teams";
import { metaApi } from "@/api/meta";
import { alertsApi, type Alert, type AlertHistoryEntry } from "@/api/alerts";
import { useAuthStore } from "@/stores/auth";
import { sourcesApi } from "@/api/sources";
import { exploreApi } from "@/api/explore";
import { savedQueriesApi } from "@/api/savedQueries";
import { savedViewsApi } from "@/api/savedViews";
import { useContextStore } from "@/stores/context";
import { useAskChefStore } from "@/stores/askChef";
import { useMetaStore } from "@/stores/meta";
import { useExploreHistogramStore } from "@/stores/exploreHistogram";
import { useExploreRuns } from "@/stores/exploreRuns";
import { useSavedViewsStore } from "@/stores/savedViews";
import { epochMs, parseZoneId } from "@/utils/timeWindow";
import { exploreWindowQuery } from "@/utils/alertExplore";
import { controlledApi } from "@/test/controlledApi";
import { setForbiddenHandler } from "@/api/config";
import { i18n, setLocale } from "@/i18n";
import { buildPaletteView } from "@/components/command-palette/palette";
import { navigateFromPalette } from "@/lib/exploreHandoff";
import { readRecentSources } from "@/lib/recentSources";
import {
  useExplorerNavigatorSuite,
  ok, team, source, otherTeam, otherTeamSource, sourceById, sourcesOfTeam, savedOnOtherSource, savedContent, shareOnOtherSource, deferred, evidenceA, evidenceB, setSavedViewList,
} from "@/test/explorerNavigator";

vi.mock("@/api/windowed", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/api/windowed")>();
  return { ...actual, streamWindowedQuery: vi.fn(actual.streamWindowedQuery) };
});

describe("Explorer history navigation", () => {
  const { mountExplorer, unmountExplorer, flush, settle, enablePalette, paletteInput, captureChefTurns, savedView, expectOpen, expectOneRun } = useExplorerNavigatorSuite();

  it('leaves the current results, URL and limit intact when opening Ask', async () => {
    const { router, host, query } = await mountExplorer({ team: '1', source: '3', q: 'status=500', t: '7d', limit: '250' });
    await settle();
    await enablePalette();
    const sent = captureChefTurns();
    const before = router.currentRoute.value.fullPath;
    const count = query.mock.calls.length;
    await host.open();
    const input = await paletteInput('? explain these errors');
    await vi.waitFor(() => expect(document.body.textContent).toContain('Ask Chef: explain these errors'));
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, shiftKey: true, bubbles: true }));
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(router.currentRoute.value.fullPath).toBe(before);
    expect(query.mock.calls).toHaveLength(count);
  });

  it('cancels a scoped Ask with Escape while a router guard is pending', async () => {
    const { router, host } = await mountExplorer();
    await settle();
    await router.push('/admin');
    await enablePalette();
    const waiting = deferred();
    const started = deferred();
    router.beforeEach(async to => { if (to.path === '/logs/explore') { started.release(); await waiting.done; } });
    const sent = captureChefTurns();
    await host.open();
    const input = await paletteInput('@search/search-logs ? explain these errors');
    await vi.waitFor(() => expect(document.body.textContent).toContain('Ask Chef: explain these errors'));
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, shiftKey: true, bubbles: true }));
    await started.done;
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    waiting.release();
    await vi.waitFor(() => expect(router.currentRoute.value.query.source).toBe('7'));
    await settle();
    expect(sent).toEqual([]);
  });

  it('keeps the newer Ask busy when a superseded navigation finishes', async () => {
    const { router, host } = await mountExplorer();
    await settle();
    await router.push('/admin');
    await enablePalette();
    const first = deferred();
    const second = deferred();
    const firstStarted = deferred();
    const secondStarted = deferred();
    router.beforeEach(async to => {
      if (to.path !== '/logs/explore') return;
      if (to.query.source === '3') { firstStarted.release(); await first.done; }
      if (to.query.source === '7') { secondStarted.release(); await second.done; }
    });
    const sent = captureChefTurns();
    await host.open();
    const input = await paletteInput('@payments/checkout-logs ? first question');
    await vi.waitFor(() => expect(document.body.textContent).toContain('Ask Chef: first question'));
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, shiftKey: true, bubbles: true }));
    await firstStarted.done;
    await paletteInput('@search/search-logs ? second question');
    await vi.waitFor(() => expect(document.body.textContent).toContain('Ask Chef: second question'));
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, shiftKey: true, bubbles: true }));
    await secondStarted.done;
    first.release();
    await flush();
    await nextTick();
    const opening = document.querySelector('[role="status"]')?.textContent;
    second.release();
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(opening).toContain(i18n.global.t('palette.ask.opening'));
    expect(sent[0]).toMatchObject({ source_id: 7, message: 'second question' });
  });

  it('cancels a pending Ask with Escape after navigation has closed the palette', async () => {
    const { router, host, store } = await mountExplorer();
    await settle();
    await router.push('/admin');
    await enablePalette();
    const waiting = deferred();
    const started = deferred();
    vi.mocked(sourcesApi.getTeamSource).mockImplementation(async () => { started.release(); await waiting.done; return ok(otherTeamSource); });
    const sent = captureChefTurns();
    await host.open();
    const input = await paletteInput('@search/search-logs ? explain these errors');
    await vi.waitFor(() => expect(document.body.textContent).toContain('Ask Chef: explain these errors'));
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, shiftKey: true, bubbles: true }));
    await started.done;
    await vi.waitFor(() => expect(host.state.value.kind).toBe('closed'));
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    waiting.release();
    await vi.waitFor(() => expect(store.sourceId).toBe(7));
    await settle();
    expect(sent).toEqual([]);
  });

  it.each([false, true])('does not leave the new page when an abandoned alert lookup finishes (reopen=%s)', async reopen => {
    const { router, host } = await mountExplorer();
    await settle();
    await router.push('/admin');
    await enablePalette();
    const alert: Alert = { id: 5, source_id: 3, name: 'Error rate', query_language: 'logchefql', editor_mode: 'condition', query: '', condition_json: 'status>=500', lookback_seconds: 3600, threshold_operator: 'gt', threshold_value: 0, frequency_seconds: 60, severity: 'warning', destination_ids: [], no_data_policy: 'zero', notify_on_resolve: true, is_active: true, last_state: 'resolved', created_at: '', updated_at: '' };
    const entry: AlertHistoryEntry = { id: 9, alert_id: 5, group_key: '', status: 'triggered', triggered_at: '2026-10-20T00:00:00Z', created_at: '' };
    vi.mocked(alertsApi.list).mockResolvedValue({ status: 'success', data: [alert] });
    const waiting = deferred();
    const started = deferred();
    vi.spyOn(alertsApi, 'get').mockImplementation(async () => { started.release(); await waiting.done; return ok(alert); });
    vi.spyOn(alertsApi, 'history').mockResolvedValue({ status: 'success', data: [entry] });
    const sent = captureChefTurns();
    await host.open();
    await paletteInput('error rate');
    await vi.waitFor(() => expect(document.body.textContent).toContain('Investigate with Ask Chef'));
    const secondary = [...document.querySelectorAll<HTMLElement>('[role="option"]')].find(row => row.textContent?.includes('Investigate with Ask Chef'));
    if (!secondary) throw new Error('missing alert action');
    secondary.click();
    await started.done;
    await router.push('/logs/library');
    if (reopen) {
      await host.open();
      await nextTick();
    }
    waiting.release();
    await flush();
    await settle();
    expect(router.currentRoute.value.path).toBe('/logs/library');
    expect(sent).toEqual([]);
  });

  it('completes a tagged admin Ask after the real host closes the palette on navigation', async () => {
    const { router, host } = await mountExplorer();
    await settle();
    await router.push('/admin');
    await enablePalette();
    const sent = captureChefTurns();
    await host.open();
    const input = await paletteInput('@payments/checkout-logs ? why did errors spike last:1h');
    await vi.waitFor(() => expect(document.body.textContent).toContain('Ask Chef: why did errors spike'));
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, shiftKey: true, bubbles: true }));
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(host.state.value.kind).toBe('closed');
    expect(router.currentRoute.value.path).toBe('/logs/explore');
    expect(sent[0]).toMatchObject({ team_id: 1, source_id: 3, message: 'why did errors spike', context: { kind: 'explorer' } });
    await settle();
    expect(useAskChefStore().transcript).toHaveLength(2);
    expect(sent).toHaveLength(1);
  });

  it('completes an alert investigation after the real host closes the palette on navigation', async () => {
    const { router, host } = await mountExplorer();
    await settle();
    await router.push('/admin');
    await enablePalette();
    const alert: Alert = { id: 5, source_id: 3, name: 'Error rate', query_language: 'logchefql', editor_mode: 'condition', query: '', condition_json: 'status>=500', lookback_seconds: 300, threshold_operator: 'gt', threshold_value: 5, frequency_seconds: 60, severity: 'warning', destination_ids: [], no_data_policy: 'zero', notify_on_resolve: true, is_active: true, last_state: 'resolved', created_at: '', updated_at: '' };
    const entry: AlertHistoryEntry = { id: 9, alert_id: 5, group_key: '', status: 'triggered', triggered_at: '2026-10-20T00:00:00Z', created_at: '' };
    vi.mocked(alertsApi.list).mockResolvedValue({ status: 'success', data: [alert] });
    vi.spyOn(alertsApi, 'get').mockResolvedValue({ status: 'success', data: alert });
    vi.spyOn(alertsApi, 'history').mockResolvedValue({ status: 'success', data: [entry] });
    const sent = captureChefTurns();
    await host.open();
    await paletteInput('error rate');
    await vi.waitFor(() => expect(document.body.textContent).toContain('Investigate with Ask Chef'));
    const secondary = [...document.querySelectorAll<HTMLElement>('[role="option"]')].find(row => row.textContent?.includes('Investigate with Ask Chef'));
    if (!secondary) throw new Error('missing alert action');
    secondary.click();
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(host.state.value.kind).toBe('closed');
    expect(router.currentRoute.value.path).toBe('/logs/explore');
    expect(sent[0]).toMatchObject({ team_id: 1, source_id: 3, context: { kind: 'alert', alert_id: 5, alert_history_id: 9 } });
    await settle();
    expect(sent).toHaveLength(1);
  });

  it('cancels an accepted Ask when the signed-in user changes while its source loads', async () => {
    const { router, host, store } = await mountExplorer();
    await settle();
    await router.push('/admin');
    await enablePalette();
    const sent = captureChefTurns();
    await host.open();
    const input = await paletteInput('@search/search-logs ? why did errors spike');
    await vi.waitFor(() => expect(document.body.textContent).toContain('Ask Chef: why did errors spike'));
    const waiting = deferred();
    const started = deferred();
    vi.mocked(sourcesApi.getTeamSource).mockImplementation(async () => { started.release(); await waiting.done; return ok(otherTeamSource); });
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, shiftKey: true, bubbles: true }));
    await started.done;
    useAuthStore().clearState();
    waiting.release();
    await vi.waitFor(() => expect(store.sourceId).toBe(7));
    await flush();
    expect(sent).toEqual([]);
    expect(useAskChefStore().transcript).toEqual([]);
  });

  it('reports a failed admin Ask landing without sending a turn after the palette closes', async () => {
    const { router, host, toastError } = await mountExplorer();
    await settle();
    await router.push('/admin');
    await enablePalette();
    const sent = captureChefTurns();
    await host.open();
    const input = await paletteInput('@search/search-logs ? why did errors spike');
    await vi.waitFor(() => expect(document.body.textContent).toContain('Ask Chef: why did errors spike'));
    vi.mocked(sourcesApi.getTeamSource).mockRejectedValue(new Error('source unavailable'));
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, shiftKey: true, bubbles: true }));
    await vi.waitFor(() => expect(toastError.mock.calls.some(call => call[0] === i18n.global.t('palette.ask.landingFailed'))).toBe(true));
    expect(host.state.value.kind).toBe('closed');
    expect(sent).toEqual([]);
    expect(useAskChefStore().transcript).toEqual([]);
  });

  it("acknowledges the applied palette source before sending the captured question", async () => {
    const { router, store } = await mountExplorer();
    await settle();
    vi.mocked(metaApi.getMeta).mockResolvedValue({ status: "success", data: { version: "test", http_server_timeout: "5s", max_query_limit: 100, ask_chef_enabled: true } });
    useMetaStore().clearState();
    await useMetaStore().loadMeta();
    expect(useMetaStore().askChefEnabled).toBe(true);
    const chef = useAskChefStore();
    const zone = parseZoneId('UTC');
    if (!zone) throw new Error('invalid zone');
    const captured = { subject: { kind: 'explorer' }, teamId: 2, sourceId: 7, start: Date.UTC(2026, 9, 20), end: Date.UTC(2026, 9, 21), zone, mode: 'logchefql', query: 'status>=500' } satisfies Parameters<typeof chef.openFromPalette>[0];
    const sent: unknown[] = [];
    vi.stubGlobal('fetch', vi.fn((_url: string, init: RequestInit) => {
      sent.push(JSON.parse(String(init.body)));
      return Promise.resolve(new Response('event: done\ndata: {"stop_reason":"end","tool_calls":0,"input_tokens":0,"output_tokens":0,"duration_ms":1}\n\n'));
    }));
    const landed = await navigateFromPalette(router, { path: '/logs/explore', query: exploreWindowQuery(captured) }, true);
    expect(landed).toBe(true);
    expect(useContextStore().teamId).toBe(2);
    expect(store.sourceId).toBe(7);
    await chef.openFromPalette(captured, 'why?');
    await settle();
    expect(chef.transcript).toHaveLength(2);
    expect(sent).toEqual([expect.objectContaining({ team_id: 2, source_id: 7, message: 'why?', context: { kind: 'explorer', start: captured.start, end: captured.end, query: captured.query, mode: captured.mode } })]);
  });

  it("rejects a fallback source and failed source application in the Ask handoff", async () => {
    const { router } = await mountExplorer();
    await settle();
    const missing = await navigateFromPalette(router, { path: '/logs/explore', query: { team: '1', source: '999', q: 'status=500', t: '1h' } }, true);
    expect(missing).toBe(false);
    await settle();
    vi.mocked(sourcesApi.getTeamSource).mockRejectedValue(new Error('source unavailable'));
    const failed = await navigateFromPalette(router, { path: '/logs/explore', query: { team: '1', source: '4', q: 'status=500', t: '1h' } }, true);
    expect(failed).toBe(false);
  });

  it("ignores previous-source shown results when capturing the Explorer window", async () => {
    const { store } = await mountExplorer({ team: '1', source: '3', q: 'level=error', t: '7d' });
    await settle();
    const chef = useAskChefStore();
    const shown = useExploreRuns().shown;
    expect(shown?.source.id).toBe(3);
    expect(chef.explorerContext()).toMatchObject({ start: shown?.resolved.start, end: shown?.resolved.end });
    useContextStore().selectSource(4);
    store.setWindow({ kind: 'absolute', start: epochMs(1000), end: epochMs(2000) });
    expect(chef.explorerContext()).toMatchObject({ sourceId: 4, start: 1000, end: 2000 });
    useContextStore().selectTeam(2);
    useContextStore().selectSource(3);
    expect(chef.explorerContext()).toMatchObject({ teamId: 2, sourceId: 3, start: 1000, end: 2000 });
  });

  it("reruns the palette's generated URL without padding Back history", async () => {
    const { router, query } = await mountExplorer();
    await settle();
    await router.push('/logs/library');
    const text = '@payments/checkout-logs level="error" last:15m';
    const zone = parseZoneId('UTC');
    if (!zone) throw new Error('invalid zone');
    const result = buildPaletteView(text, { start: text.length, end: text.length }, {
      schemaFields: new Set(), askChefEnabled: false, explorer: null, viewer: { isAdmin: false, isAnyTeamAdmin: false, alertsEnabled: false, oauthEnabled: false },
      routeName: null, current: null, recents: [], theme: 'light', timezone: 'utc', zone, now: epochMs(0), locale: 'en', pages: [],
      t: (key, named) => i18n.global.t(key, named ?? {}),
    }, {
      teams: { state: 'ready', value: [{ id: 1, name: 'payments', slug: 'payments' }], at: epochMs(0) },
      sourcesByTeam: new Map([[1, { state: 'ready', value: [{ id: 3, teamId: 1, name: 'checkout-logs', slug: 'checkout-logs', typeLabel: 'ClickHouse', connected: true, logchefql: true }], at: epochMs(0) }]]),
      savedQueries: { state: 'idle' }, dashboards: { state: 'idle' }, alerts: { state: 'idle' }, collections: { state: 'idle' },
    });
    const effect = result.modEnter;
    if (effect?.kind !== 'navigate') throw new Error('palette did not build a URL');
    await navigateFromPalette(router, effect.to); await settle();
    const fullPath = router.currentRoute.value.fullPath;
    expect(router.currentRoute.value.query.limit).toBe('100');
    const before = query.mock.calls.length;
    for (const expected of [before + 1, before + 2]) {
      const pushes = vi.spyOn(router, 'push');
      await navigateFromPalette(router, effect.to);
      await vi.waitFor(() => expect(query.mock.calls.length).toBe(expected)); await settle();
      expect(router.currentRoute.value.fullPath).toBe(fullPath);
      expect(pushes).not.toHaveBeenCalled(); pushes.mockRestore();
    }
    router.back();
    await vi.waitFor(() => expect(router.currentRoute.value.path).toBe('/logs/library'));
  });

  it("records confirmed normal source visits for the signed-in user", async () => {
    const { router } = await mountExplorer();
    await settle();
    expect(readRecentSources("1")[0]).toMatchObject({ teamId: 1, sourceId: 3 });
    await router.push({ path: "/logs/explore", query: { team: "1", source: "4" } });
    await settle();
    expect(readRecentSources("1").map(recent => recent.sourceId)).toEqual([4, 3]);
  });

  it("opens a URL's view under the query it names and keeps view in the URL", async () => {
    setSavedViewList({ views: [savedView(12, "errors")], default_view_id: null });
    const { router, query, toastError } = await mountExplorer({ team: "1", source: "3", view: "12", q: 'level="error"', t: "1h" });
    await settle();
    expect(useSavedViewsStore().activeViewId).toBe(12);
    expect(router.currentRoute.value.query).toMatchObject({ view: "12", q: 'level="error"' });
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'level="error"' });
    expect(toastError).not.toHaveBeenCalled();
  });

  it("drops a view the caller cannot read with one toast and still runs the query", async () => {
    const { router, query, toastError } = await mountExplorer({ team: "1", source: "3", view: "99", q: 'level="error"' });
    await settle();
    expect(toastError).toHaveBeenCalledExactlyOnceWith(i18n.global.t("explore.viewUnavailable"), expect.anything());
    expect(router.currentRoute.value.query.view).toBeUndefined();
    expect(useSavedViewsStore().activeViewId).toBeNull();
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'level="error"' });
  });

  it("opens with no view and one toast when the views fail to load", async () => {
    const { router, toastError } = await mountExplorer({ team: "1", source: "3", view: "12" }, () => {
      vi.spyOn(savedViewsApi, "list").mockRejectedValue({ status: "error", message: "down", error_type: "ServerError" });
    });
    await settle();
    expect(toastError).toHaveBeenCalledExactlyOnceWith(i18n.global.t("explore.viewsLoadFailed"), expect.anything());
    expect(router.currentRoute.value.query.view).toBeUndefined();
  });

  it("opens a source under the remembered view", async () => {
    setSavedViewList({ views: [savedView(12, "errors")], default_view_id: null });
    localStorage.setItem("logchef-activeView-1-3", "12");
    const { router } = await mountExplorer();
    await settle();
    expect(router.currentRoute.value.query.view).toBe("12");
  });

  const noDraft = () => localStorage.removeItem("logchef.explore.draft.1.3");

  it("opens the default view with its filter and range, keeps a typed condition across picks and resets to the view", async () => {
    setSavedViewList({ views: [savedView(12, "errors", { filter: 'level="error"', time_range: "1h" }), savedView(13, "wide")], default_view_id: 12 });
    const { router, store, nav, query } = await mountExplorer({ team: "1", source: "3" }, noDraft);
    await settle();
    expect(useSavedViewsStore().activeViewId).toBe(12);
    expect(router.currentRoute.value.query).toMatchObject({ view: "12", q: 'level="error"', t: "1h" });
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'level="error"' });

    // A header condition writes LogchefQL into the editor and runs it.
    store.setLogchefqlCode('level="error" and host="a"');
    nav.run();
    await settle();
    const runs = query.mock.calls.length;
    nav.selectView(13);
    await settle();
    expect(store.logchefqlCode).toBe('level="error" and host="a"');
    expect(query.mock.calls.length).toBe(runs);

    nav.selectView(12);
    nav.resetView();
    await settle();
    expect(store.logchefqlCode).toBe('level="error"');
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'level="error"' });
    expect(router.currentRoute.value.query).toMatchObject({ view: "12", q: 'level="error"', t: "1h" });
  });

  it("keeps the remembered No view over the default view", async () => {
    setSavedViewList({ views: [savedView(12, "errors", { filter: 'level="error"' })], default_view_id: 12 });
    localStorage.setItem("logchef-activeView-1-3", "null");
    const { router, store } = await mountExplorer({ team: "1", source: "3" }, noDraft);
    await settle();
    expect(router.currentRoute.value.query.view).toBeUndefined();
    expect(store.logchefqlCode).toBe("");
  });

  it("runs a picked view's filter when the editor is empty", async () => {
    setSavedViewList({ views: [savedView(12, "errors", { filter: 'level="error"' })], default_view_id: null });
    const { router, store, nav, query } = await mountExplorer({ team: "1", source: "3" }, noDraft);
    await settle();
    expect(store.logchefqlCode).toBe("");
    nav.selectView(12);
    await settle();
    expect(store.logchefqlCode).toBe('level="error"');
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'level="error"' });
    expect(router.currentRoute.value.query).toMatchObject({ view: "12", q: 'level="error"' });
  });

  it("picks a view without running the query again and remembers it", async () => {
    setSavedViewList({ views: [savedView(12, "errors")], default_view_id: null });
    const { router, nav, query } = await mountExplorer();
    await settle();
    const runs = query.mock.calls.length;
    const shownQuery = router.currentRoute.value.query.q;
    nav.selectView(12);
    await settle();
    expect(router.currentRoute.value.query).toMatchObject({ view: "12", q: shownQuery });
    nav.selectView(null);
    await settle();
    expect(router.currentRoute.value.query.view).toBeUndefined();
    expect(query.mock.calls.length).toBe(runs);
    expect(localStorage.getItem("logchef-activeView-1-3")).toBe("null");
  });

  // The group_by of every histogram request since the last call.
  function groupings() {
    const fetch = vi.mocked(exploreApi.getHistogramData);
    const sent = fetch.mock.calls.map(([sourceId, request]) => [sourceId, request.group_by]);
    fetch.mockClear();
    return sent;
  }

  it("groups the first histogram by the field remembered for the source", async () => {
    localStorage.setItem("logchef-histogramGroupBy-3", "level");
    const { router, nav } = await mountExplorer();
    await settle();
    expect(groupings()).toEqual([[3, "level"]]);
    // A new query keeps the grouping. Another source has its own.
    nav.newQuery();
    await settle();
    expect(groupings()).toEqual([[3, "level"]]);
    await router.push({ path: "/logs/explore", query: { team: "1", source: "4" } });
    await settle();
    expect(groupings()).toEqual([[4, undefined]]);
    await router.push({ path: "/logs/explore", query: { team: "1", source: "3" } });
    await settle();
    expect(groupings()).toEqual([[3, "level"]]);
  });

  it("fetches the histogram once with a picked view's grouping and returns to the remembered one", async () => {
    setSavedViewList({ views: [savedView(12, "hosts", { group_by: "host" }), savedView(13, "wide"), savedView(14, "plain", { group_by: "" })], default_view_id: null });
    localStorage.setItem("logchef-histogramGroupBy-3", "level");
    const { nav, query } = await mountExplorer();
    await settle();
    groupings();
    const runs = query.mock.calls.length;
    const pick = async (id: number | null) => {
      nav.selectView(id);
      await settle();
      return groupings();
    };
    expect(await pick(12)).toEqual([[3, "host"]]);
    expect(await pick(14)).toEqual([[3, undefined]]);
    // A view that sets no grouping leaves the source's own.
    expect(await pick(13)).toEqual([[3, "level"]]);
    expect(await pick(null)).toEqual([]);

    await pick(12);
    useExploreHistogramStore().setGroupByField("service");
    await settle();
    expect(groupings()).toEqual([[3, "service"]]);
    nav.resetView();
    await settle();
    expect(groupings()).toEqual([[3, "host"]]);
    expect(localStorage.getItem("logchef-histogramGroupBy-3")).toBe("level");
    expect(query.mock.calls.length).toBe(runs);
  });

  it("reopens each evidence link on Back and Forward instead of the saved draft", async () => {
    const { router, store, query } = await mountExplorer();
    await settle();

    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));
    expectOpen(router, store, query, evidenceA);

    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceB }));
    expectOpen(router, store, query, evidenceB);

    await expectOneRun(query, async () => {
      router.back();
      await vi.waitFor(() => expect(router.currentRoute.value.query.start).toBe(evidenceA.start));
    });
    expectOpen(router, store, query, evidenceA);

    await expectOneRun(query, async () => {
      router.forward();
      await vi.waitFor(() => expect(router.currentRoute.value.query.start).toBe(evidenceB.start));
    });
    expectOpen(router, store, query, evidenceB);
  });

  it("runs one query when Explorer opens", async () => {
    const { query } = await mountExplorer();
    await settle();
    expect(query).toHaveBeenCalledTimes(1);
  });

  it.each(["url", "share", "saved"])("opens an admin's %s link outside team memberships", async (entry) => {
    const requestedTeam = 14;
    const requestedSource = { ...source, id: 140 };
    const location: Record<string, string> = entry === "share" ? { share: "tok" } : entry === "saved" ? { id: "42" } : { team: "14", source: "140", q: 'level="error"' };
    const { router, query, nav } = await mountExplorer(location, () => {
      vi.mocked(teamsApi.listUserTeams).mockReturnValue(ok([team]));
      vi.mocked(sourcesApi.listTeamSources).mockImplementation(teamId => ok(teamId === requestedTeam ? [requestedSource] : sourcesOfTeam(teamId)));
      vi.mocked(sourcesApi.getTeamSource).mockImplementation((_team, sourceId) => ok(sourceId === requestedSource.id ? requestedSource : sourceById(sourceId)));
      vi.spyOn(exploreApi, "getQueryShare").mockReturnValue(ok({ ...shareOnOtherSource, team_id: requestedTeam, source_id: requestedSource.id }) as never);
      vi.spyOn(savedQueriesApi, "resolve").mockReturnValue(ok({ ...savedOnOtherSource, resolved_team_id: requestedTeam, source_id: requestedSource.id, query_content: savedContent('level="error"') }) as never);
    }, "admin");
    await settle();

    expect(nav.status.value).toBe("ready");
    expect(useContextStore().teamId).toBe(requestedTeam);
    expect(query).toHaveBeenCalledTimes(1);
    expect(query.mock.lastCall?.slice(0, 2)).toEqual([requestedTeam, requestedSource.id]);
    expect(router.currentRoute.value.query).toMatchObject({ team: "14", source: "140" });
  });

  it.each(["url", "share", "saved"])("rejects a member's %s link outside team memberships without running elsewhere", async (entry) => {
    const location: Record<string, string> = entry === "share" ? { share: "tok" } : entry === "saved" ? { id: "42" } : { team: "14", source: "140", q: 'level="error"' };
    const network = controlledApi(config => config.url === "/teams/14/sources");
    const opening = mountExplorer(location, () => {
      vi.mocked(sourcesApi.listTeamSources).mockRestore();
      vi.spyOn(exploreApi, "getQueryShare").mockReturnValue(ok({ ...shareOnOtherSource, team_id: 14, source_id: 140 }) as never);
      vi.spyOn(savedQueriesApi, "resolve").mockReturnValue(ok({ ...savedOnOtherSource, resolved_team_id: 14, source_id: 140, query_content: savedContent('level="error"') }) as never);
    });
    try {
      await vi.waitFor(() => expect(network.requests).toHaveLength(1));
      network.requests[0]?.respond(403, { status: "error", message: "Membership required", error_type: "AuthorizationError" });
      const { router, query, nav, forbidden, toastError } = await opening;
      await settle();

      expect(forbidden).not.toHaveBeenCalled();
      expect(router.currentRoute.value.path).toBe("/logs/explore");
      expect(toastError).not.toHaveBeenCalled();
      expect(nav.status.value).toBe("error");
      expect(nav.error.value).toBe(i18n.global.t("explore.teamAccessDenied"));
      expect(query).not.toHaveBeenCalled();
      expect(router.currentRoute.value.query).toEqual(location);
    } finally {
      await opening;
      network.restore();
      setForbiddenHandler(() => {});
    }
  });

  it.each(["team", "source"])("keeps the shown view and shows one localized toast when a %s pick is denied", async resource => {
    const { nav, router, store, query, forbidden, toastError } = await mountExplorer(evidenceA);
    await settle();
    const shown = { ...router.currentRoute.value.query };
    const network = controlledApi(config => config.url === (resource === "team" ? "/teams/2/sources" : "/teams/1/sources/4"));
    if (resource === "team") vi.mocked(sourcesApi.listTeamSources).mockRestore();
    else vi.mocked(sourcesApi.getTeamSource).mockRestore();
    await setLocale("fr");
    try {
      if (resource === "team") await nav.selectTeam(2);
      else await nav.selectSource(4);
      await vi.waitFor(() => expect(network.requests).toHaveLength(1));
      network.requests[0]?.respond(403, { status: "error", message: "Denied", error_type: "AuthorizationError" });
      await flush();
      await flush();

      expect(forbidden).not.toHaveBeenCalled();
      expect(router.currentRoute.value.path).toBe("/logs/explore");
      expect(router.currentRoute.value.query).toEqual(shown);
      expect(store.sourceId).toBe(source.id);
      expect(query).toHaveBeenCalledTimes(1);
      expect(toastError).toHaveBeenCalledExactlyOnceWith(i18n.global.t("explore.linkOpenFailed"), expect.objectContaining({
        description: i18n.global.t(resource === "team" ? "explore.teamAccessDenied" : "explore.sourceAccessDenied"),
      }));
    } finally { network.restore(); }
  });

  it.each(['share', 'saved'] as const)('handles a denied %s resolver with one local toast and no forbidden redirect', async entry => {
    const { router, query, forbidden, toastError, store } = await mountExplorer(evidenceA);
    await settle();
    const shown = { ...router.currentRoute.value.query };
    const network = controlledApi(config => entry === 'share'
      ? config.url === '/query-shares/denied'
      : !!config.url?.startsWith('/saved-queries/42/resolve'));
    await setLocale('fr');
    try {
      await router.push({ path: '/logs/explore', query: entry === 'share' ? { share: 'denied' } : { team: '1', id: '42' } });
      await vi.waitFor(() => expect(network.requests).toHaveLength(1));
      network.requests[0]?.respond(403, { status: 'error', message: 'Denied', error_type: 'AuthorizationError' });
      await flush();
      await flush();

      expect(forbidden).not.toHaveBeenCalled();
      expect(router.currentRoute.value.path).toBe('/logs/explore');
      expect(router.currentRoute.value.query).toEqual(shown);
      expect(store.sourceId).toBe(source.id);
      expect(query).toHaveBeenCalledTimes(1);
      expect(toastError).toHaveBeenCalledExactlyOnceWith(i18n.global.t('explore.linkOpenFailed'), expect.objectContaining({
        description: i18n.global.t('explore.sourceAccessDenied'),
      }));
    } finally { network.restore(); }
  });

  it.each(['url', 'share', 'saved'] as const)('opens a fallback for an unavailable source in a %s link without running its query', async entry => {
    const requestedSourceId = 900;
    const location: Record<string, string> = entry === 'share' ? { share: 'tok' }
      : entry === 'saved' ? { team: '1', id: '42' }
      : { team: '1', source: String(requestedSourceId), mode: 'logchefql', q: 'private="yes"' };
    await setLocale('fr');
    const { router, nav, store, query, toastError } = await mountExplorer(location, () => {
      vi.spyOn(exploreApi, 'getQueryShare').mockReturnValue(ok({ ...shareOnOtherSource, source_id: requestedSourceId }) as never);
      vi.spyOn(savedQueriesApi, 'resolve').mockReturnValue(ok({ ...savedOnOtherSource, source_id: requestedSourceId, query_content: savedContent('private="yes"') }) as never);
    });
    await settle();

    expect(nav.status.value).toBe('ready');
    expect(store.sourceId).toBe(source.id);
    expect(router.currentRoute.value.query).toEqual({ team: String(team.id), source: String(source.id) });
    expect(query).not.toHaveBeenCalled();
    expect(toastError).toHaveBeenCalledExactlyOnceWith(i18n.global.t('explore.linkOpenFailed'), expect.objectContaining({
      description: i18n.global.t('explore.sourceUnavailableFallback', { sourceId: requestedSourceId, sourceName: source.name }),
    }));

    const recorded = router.currentRoute.value.fullPath;
    unmountExplorer();
    const reloaded = await mountExplorer(recorded);
    await settle();

    expect(reloaded.query.mock.calls.every(([, sourceId, request]) =>
      sourceId !== source.id || (request.query !== 'private="yes"' && request.query !== shareOnOtherSource.payload.query),
    )).toBe(true);
  });

  it("does not repeat an error toast already shown by the interceptor", async () => {
    const { nav, toastError } = await mountExplorer();
    await settle();
    vi.mocked(sourcesApi.getTeamSource).mockRejectedValue({ status: "error", message: "Already shown", error_type: "SecurityError", _toastShown: true });
    await nav.selectSource(4);
    await flush();
    await flush();
    expect(toastError).not.toHaveBeenCalled();
  });

  it.each([false, true])("rejects a nonexistent admin team while preserving the shown view, already open=%s", async alreadyOpen => {
    const network = controlledApi(config => config.url === "/teams/999");
    try {
      const opening = mountExplorer(alreadyOpen ? evidenceA : { team: "999" }, () => {
        vi.mocked(teamsApi.getTeam).mockRestore();
        vi.mocked(sourcesApi.listTeamSources).mockImplementation(id => ok(id === 999 ? [] : sourcesOfTeam(id)));
      }, "admin");
      if (alreadyOpen) {
        const { router } = await opening;
        await settle();
        await router.push({ path: "/logs/explore", query: { team: "999" } });
      }
      await vi.waitFor(() => expect(network.requests).toHaveLength(1));
      network.requests[0]?.respond(404, { status: "error", message: "Unknown team", error_type: "NotFoundError" });
      const { nav, router, store, query, toastError } = await opening;
      await flush();
      await flush();
      expect(nav.status.value).toBe(alreadyOpen ? "ready" : "error");
      if (alreadyOpen) {
        expect(router.currentRoute.value.query).toMatchObject({ team: "1", source: "3", q: evidenceA.q });
        expect(store.sourceId).toBe(source.id);
        expect(toastError).toHaveBeenCalledExactlyOnceWith(i18n.global.t("explore.linkOpenFailed"), expect.objectContaining({ description: i18n.global.t("explore.teamNotFound") }));
      } else {
        expect(nav.error.value).toBe(i18n.global.t("explore.teamNotFound"));
        expect(query).not.toHaveBeenCalled();
      }
    } finally { network.restore(); }
  });

  it("shows the teams load failure for an explicit team instead of denying access", async () => {
    const network = controlledApi(config => config.url?.startsWith("/teams/14/sources") === true);
    const opening = mountExplorer({ team: "14", source: "140" }, () => {
      vi.mocked(teamsApi.listUserTeams).mockRejectedValue({ status: "error", message: "Unavailable", error_type: "ServerError" });
      vi.mocked(sourcesApi.listTeamSources).mockRestore();
      vi.mocked(sourcesApi.getTeamSource).mockRestore();
    });
    try {
      const { router, nav, query, forbidden } = await opening;
      for (const request of network.requests) request.respond(403, { status: "error", message: "Membership required", error_type: "AuthorizationError" });
      await settle();

      expect(forbidden).not.toHaveBeenCalled();
      expect(router.currentRoute.value.path).toBe("/logs/explore");
      expect(nav.status.value).toBe("error");
      expect(nav.error.value).toBe(i18n.global.t("access.loadTeamsFailed"));
      expect(query).not.toHaveBeenCalled();
    } finally {
      await opening;
      network.restore();
      setForbiddenHandler(() => {});
    }
  });

  it("loads a linked team's sources and source details while the teams load", async () => {
    const teamsLoaded = deferred();
    const opening = mountExplorer({ team: "1", source: "3" }, () => {
      vi.mocked(teamsApi.listUserTeams).mockImplementation(async () => {
        await teamsLoaded.done;
        return { status: "success", data: [team, otherTeam] } as never;
      });
    });
    await vi.waitFor(() => expect(sourcesApi.getTeamSource).toHaveBeenCalledWith(team.id, source.id, expect.anything()));
    expect(sourcesApi.listTeamSources).toHaveBeenCalledWith(team.id, expect.anything());
    expect(useExploreRuns().current).toBeNull();
    teamsLoaded.release();
    const { nav, query } = await opening;
    await settle();

    expect(nav.status.value).toBe("ready");
    expect(sourcesApi.listTeamSources).toHaveBeenCalledTimes(1);
    expect(sourcesApi.getTeamSource).toHaveBeenCalledTimes(1);
    expect(query.mock.lastCall?.slice(0, 2)).toEqual([team.id, source.id]);
  });

  it("opens a newly granted team even while the memberships list is stale", async () => {
    const granted = { ...source, id: 140 };
    const { nav, query } = await mountExplorer({ team: "14", source: "140" }, () => {
      vi.mocked(sourcesApi.listTeamSources).mockImplementation(teamId => ok(teamId === 14 ? [granted] : sourcesOfTeam(teamId)));
      vi.mocked(sourcesApi.getTeamSource).mockReturnValue(ok(granted));
    });
    await settle();
    expect(nav.status.value).toBe("ready");
    expect(query.mock.lastCall?.slice(0, 2)).toEqual([14, 140]);
  });

  it("does not request abandoned source details after a pending team pick is superseded", async () => {
    const { nav, query } = await mountExplorer(evidenceA);
    await settle();
    const ready = deferred();
    vi.mocked(sourcesApi.listTeamSources).mockImplementation(async teamId => {
      if (teamId === otherTeam.id) await ready.done;
      return ok(sourcesOfTeam(teamId));
    });
    const before = query.mock.calls.length;
    await nav.selectTeam(otherTeam.id);
    await vi.waitFor(() => expect(sourcesApi.listTeamSources).toHaveBeenCalledWith(otherTeam.id, expect.anything()));
    await nav.selectTeam(team.id);
    await flush();
    ready.release();
    await flush();
    await flush();
    expect(sourcesApi.getTeamSource).not.toHaveBeenCalledWith(otherTeam.id, otherTeamSource.id, expect.anything());
    expect(nav.status.value).toBe("ready");
    expect(query).toHaveBeenCalledTimes(before);
  });
});
