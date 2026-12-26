import { describe, expect, it, vi } from "vitest";
import { createApp, h } from "vue";
import { sourcesApi } from "@/api/sources";
import { logchefqlApi } from "@/api/logchefql";
import { exploreApi } from "@/api/explore";
import { savedQueriesApi, type ResolvedSavedQuery } from "@/api/savedQueries";
import { streamWindowedQuery, type WindowedEvent } from "@/api/windowed";
import { useContextStore } from "@/stores/context";
import { useExploreRuns } from "@/stores/exploreRuns";
import { useSourcesStore } from "@/stores/sources";
import { useExploreHistogramStore } from "@/stores/exploreHistogram";
import { useVariableStore } from "@/stores/variables";
import { i18n } from "@/i18n";
import FieldSideBar from "@/components/field-sidebar/FieldSideBar.vue";
import WindowedSearchPanel from "@/views/explore/components/WindowedSearchPanel.vue";
import {
  useExplorerNavigatorSuite,
  ok, team, source, otherSource, sqlOnlySource, windowedSource, sourceById, savedOnOtherSource, savedContent, shareForm, saveForm, noLogs, untilAborted, searchWindows, streamWindows, windowRows, deferred, evidenceA, evidenceB,
} from "@/test/explorerNavigator";

vi.mock("@/api/windowed", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/api/windowed")>();
  return { ...actual, streamWindowedQuery: vi.fn(actual.streamWindowedQuery) };
});

describe("Explorer history navigation", () => {
  const { mountExplorer, flush, settle, share, stubShareAndSave, expectSqlWindow, idleStart, idle } = useExplorerNavigatorSuite();
  type Mounted = Awaited<ReturnType<typeof mountExplorer>>;

  const windowedLink = { team: "1", source: String(windowedSource.id), mode: "logchefql", q: 'level="info"', t: "15m" };
  const shownPage = [{ type: "plan", windows: [searchWindows[0]], complete: false }, windowRows(searchWindows[0], "info"), { type: "end", complete: true }] as WindowedEvent[];
  // A search that shows newer rows and offers Load older.
  const pagedSearch = () => streamWindows((request) => request.cursor === "second"
    ? [windowRows(searchWindows[1], "older"), { type: "end", complete: true }]
    : [{ type: "plan", windows: searchWindows, cursor: "first", complete: false }, windowRows(searchWindows[0], "newer", "second"), { type: "end", cursor: "second", complete: false }]);
  const searchRequests = () => vi.mocked(streamWindowedQuery).mock.calls.map(([, , request]) => request).filter((request) => !request.count);

  // The windowed search panel as Explorer wires it.
  function mountPanel({ pinia, nav }: Mounted) {
    const host = document.createElement("div");
    const panel = createApp({ render: () => h(WindowedSearchPanel, { onStop: () => nav.cancel(), onPage: nav.page }) }).use(pinia).use(i18n);
    panel.mount(host);
    const find = (label: string) => [...host.querySelectorAll("button")].find((button) => button.textContent?.trim() === label);
    return {
      buttons: () => [...host.querySelectorAll("button")].map((button) => button.textContent?.trim()),
      text: () => host.textContent ?? "",
      click: async (label: string) => (await vi.waitFor(() => {
        const button = find(label);
        if (!button) throw new Error(`no ${label} button`);
        return button;
      })).click(),
      unmount: () => panel.unmount(),
    };
  }

  // A windowed LogsQL run takes the interval for {{__interval}}: 15 minutes at about
  // 100 buckets is 9 s, so the next window up, 10s. LogchefQL takes no macro.
  it.each([
    ["sends the interval with a windowed LogsQL run", { team: windowedLink.team, source: windowedLink.source, t: windowedLink.t, mode: "native", sql: "* | stats by (_time:{{__interval}} offset {{__tz_offset}}) count() as n" }, "logsql", "10s"],
    ["sends no interval with a windowed LogchefQL run", windowedLink, "logchefql", undefined],
  ] as const)("%s", async (_name, link, language, interval) => {
    await mountExplorer(link, () => streamWindows(() => shownPage));
    await settle();
    const request = searchRequests().at(-1);
    expect(request).toMatchObject({ query_language: language });
    expect(request?.interval).toBe(interval);
  });

  it("types only real timestamps as dates in a windowed result", async () => {
    const log = { _time: searchWindows[0].start, pod: "svc-12", build: "2026", seen_at: "2026-09-01T00:01:30.123456789+05:30" };
    await mountExplorer(windowedLink, () => streamWindows(() => [
      shownPage[0], { type: "rows", window: searchWindows[0], status: "complete", logs: [log], complete: false }, shownPage[2],
    ]));
    await settle();
    expect(Object.fromEntries((useExploreRuns().shown?.results?.columns ?? []).map((column) => [column.name, column.type]))).toEqual({
      _time: "DateTime64", pod: "String", build: "String", seen_at: "DateTime64",
    });
  });

  it("records, filters the sidebar with and replays a windowed Run stopped after it showed rows", async () => {
    const { router, store, nav, rows, pinia } = await mountExplorer(windowedLink, () => streamWindows(() => shownPage));
    await settle();
    const fieldValues = vi.spyOn(sourcesApi, "getFieldValues").mockImplementation(
      (_teamId, _sourceId, fieldName, fieldType) => ok({ field_name: fieldName, field_type: fieldType, is_low_cardinality: false, values: [], total_distinct: 0 }),
    );
    const sidebar = createApp({
      render: () => h(FieldSideBar, { fields: [{ name: "level", type: "Int64" }], expanded: true, teamId: team.id, sourceId: windowedSource.id, source: windowedSource }),
    }).use(pinia).use(i18n);
    sidebar.mount(document.createElement("div"));
    try {
      await vi.waitFor(() => expect(fieldValues).toHaveBeenCalled());
      fieldValues.mockClear();
      streamWindows(() => [{ type: "plan", windows: searchWindows, cursor: "first", complete: false }, windowRows(searchWindows[0], "error", "second")]);
      store.setLogchefqlCode('level="error"');
      const running = nav.run();
      await vi.waitFor(() => expect(rows().map((row) => row._msg)).toEqual(["error"]));
      await nav.cancel();
      await running;
      await settle();

      expect(router.currentRoute.value.query.q).toBe('level="error"');
      await vi.waitFor(() => expect(fieldValues).toHaveBeenCalled());
      expect(fieldValues.mock.lastCall?.slice(8, 10)).toEqual(["logchefql", 'level="error"']);

      streamWindows(() => shownPage);
      store.setLogchefqlCode('level="draft" and');
      nav.setWindow({ kind: "relative", spec: "1h" });
      await settle();
      expect(vi.mocked(streamWindowedQuery).mock.lastCall?.[2]).toMatchObject({ query_text: 'level="error"' });
      expect(router.currentRoute.value.query).toMatchObject({ q: 'level="error"', t: "1h" });
    } finally {
      sidebar.unmount();
    }
  });

  it.each(["stopped", "failed"])("keeps the shown histogram and coverage after a windowed Run %s before rows", async (outcome) => {
    const counted = { ...windowedSource, connection: { base_url: "http://logs.test", optimizer: { enabled: true, histogram_enabled: true } } };
    const explorer = await mountExplorer(windowedLink, () => {
      vi.mocked(sourcesApi.getTeamSource).mockImplementation((_teamId: number, sourceId: number) => ok(sourceId === counted.id ? counted : sourceById(sourceId)) as never);
      streamWindows((request) => request.query_text === windowedLink.q ? shownPage : [
        { type: "plan", windows: searchWindows, cursor: "first", complete: false },
        { type: "window", window: searchWindows[0], status: "running", cursor: "first", complete: false },
        ...(outcome === "failed" ? [{ type: "end" as const, message: "search failed", complete: false }] : []),
      ]);
    });
    const { store, nav, rows, banner } = explorer;
    await settle();
    const histogram = () => useExploreRuns().shown?.search?.histogram ?? [];
    await vi.waitFor(() => expect(histogram()).toHaveLength(1));
    const panel = mountPanel(explorer);
    try {
      store.setLogchefqlCode('level="error"');
      nav.run();
      if (outcome === "stopped") {
        await vi.waitFor(() => expect(useExploreRuns().current?.search?.coverage).toHaveLength(2));
        expect(histogram()).toHaveLength(1);
        expect(panel.text()).toContain("Searched 1 of 1");
        nav.cancel();
      }
      await settle();
      await flush();
      expect(rows().map((row) => row._msg)).toEqual(["info"]);
      expect(histogram()).toHaveLength(1);
      expect(panel.text()).toContain("Searched 1 of 1");
      expect(panel.buttons()).toEqual([]);
      expect(banner()).toBe(outcome === "failed" ? "search failed" : null);
    } finally {
      panel.unmount();
    }
  });

  it("replaces the windowed histogram when the new Run first shows rows", async () => {
    const counted = { ...windowedSource, connection: { base_url: "http://logs.test", optimizer: { enabled: true, histogram_enabled: true } } };
    const explorer = await mountExplorer(windowedLink, () => {
      vi.mocked(sourcesApi.getTeamSource).mockImplementation((_teamId, sourceId) => ok(sourceId === counted.id ? counted : sourceById(sourceId)));
      streamWindows(() => shownPage);
    });
    const { store, nav, rows } = explorer;
    await settle();
    const histogram = () => useExploreRuns().shown?.search?.histogram ?? [];
    await vi.waitFor(() => expect(histogram()).toHaveLength(1));
    const firstPage = deferred();
    const ended = deferred();
    vi.mocked(streamWindowedQuery).mockImplementation(async (_teamId, _sourceId, _request, _signal, onEvent) => {
      onEvent({ type: "plan", windows: searchWindows, cursor: "first", complete: false });
      await firstPage.done;
      onEvent({ ...windowRows(searchWindows[0], "error"), logs: [{ _time: searchWindows[0].start, _msg: "error" }, { _time: searchWindows[0].start, _msg: "error" }] });
      await ended.done;
      onEvent({ type: "end", complete: true });
    });
    store.setLogchefqlCode('level="error"');
    nav.run();
    await flush();
    expect(histogram()).toHaveLength(1);
    firstPage.release();
    await vi.waitFor(() => expect(rows()).toHaveLength(2));
    expect(histogram()).toEqual([]);
    ended.release();
    await settle();
    expect(histogram().map((bucket) => bucket.log_count)).toEqual([2]);
  });

  it("keeps Cancel on the query a pick starts after aborting the running one", async () => {
    const { store, query, nav, isRunning } = await mountExplorer(evidenceA);
    await settle();
    query.mockImplementationOnce((_team, _source, _request, options) => untilAborted(options?.signal));
    query.mockImplementationOnce((_team, _source, _request, options) => untilAborted(options?.signal));
    store.setLogchefqlCode('slow="yes"');
    void nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'slow="yes"' }));

    await nav.selectSource(otherSource.id);
    await vi.waitFor(() => expect(query.mock.lastCall?.[1]).toBe(otherSource.id));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(isRunning()).toBe(true);

    const picked = query.mock.lastCall?.[3]?.signal;
    await nav.cancel();
    expect(picked?.aborted).toBe(true);
    await settle();
    expect(isRunning()).toBe(false);
  });
  it("opens a saved query link that a Run's first rows arrive during", async () => {
    const { router, store, query, nav } = await mountExplorer(evidenceA);
    await settle();
    const ran = deferred();
    query.mockImplementationOnce(async () => { await ran.done; return ok(noLogs) as never; });
    store.setLogchefqlCode('slow="yes"');
    nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'slow="yes"' }));
    const resolved = deferred();
    vi.spyOn(savedQueriesApi, "resolve").mockImplementation(async () => {
      await resolved.done;
      return ok({ ...savedOnOtherSource, source_id: source.id, query_content: savedContent('saved="yes"') }) as never;
    });
    await router.push({ path: "/logs/explore", query: { team: "1", source: "3", id: "42" } });
    ran.release();
    await flush();
    resolved.release();
    await vi.waitFor(() => expect(store.logchefqlCode).toBe('saved="yes"'));
    await settle();
    expect(router.currentRoute.value.query).toEqual({ team: "1", source: "3", id: "42" });
  });

  it("opens a source picked while a Run was running", async () => {
    const { router, store, nav, query } = await mountExplorer(evidenceA);
    await settle();
    const ran = deferred();
    const details = deferred();
    query.mockImplementationOnce(async () => { await ran.done; return ok(noLogs) as never; });
    vi.mocked(sourcesApi.getTeamSource).mockImplementation(async (_teamId, sourceId) => {
      if (sourceId === otherSource.id) await details.done;
      return ok(sourceById(sourceId)) as never;
    });
    store.setLogchefqlCode('slow="yes"');
    nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'slow="yes"' }));
    await nav.selectSource(otherSource.id);
    ran.release();
    await flush();
    details.release();
    await vi.waitFor(() => expect(store.sourceId).toBe(otherSource.id));
    await settle();
    expect(router.currentRoute.value.query.source).toBe(String(otherSource.id));
  });

  it("stays on the page the user left while a Run was running", async () => {
    const { router, store, query, nav } = await mountExplorer(evidenceA);
    await settle();
    const ran = deferred();
    query.mockImplementationOnce(async () => { await ran.done; return ok(noLogs) as never; });
    store.setLogchefqlCode('slow="yes"');
    nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'slow="yes"' }));
    await router.push({ path: "/dashboards" });
    ran.release();
    await flush();
    await flush();
    expect(router.currentRoute.value.path).toBe("/dashboards");
  });

  it.each(["while the user is away", "after the user returns"])("records a Run whose rows arrive %s on another logs page", async (arrival) => {
    const { router, store, query, nav, rows } = await mountExplorer(evidenceA);
    await settle();
    const ran = deferred();
    query.mockImplementationOnce(async () => { await ran.done; return ok({ ...noLogs, logs: [{ msg: "slow" }] }) as never; });
    store.setLogchefqlCode('slow="yes"');
    nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'slow="yes"' }));
    await router.push({ path: "/logs/library" });
    if (arrival === "while the user is away") {
      ran.release();
      await flush();
    }
    router.back();
    await vi.waitFor(() => expect(router.currentRoute.value.path).toBe("/logs/explore"));
    ran.release();
    await settle();
    await flush();
    expect(rows().map((row) => row.msg)).toEqual(["slow"]);
    expect(router.currentRoute.value.query.q).toBe('slow="yes"');
    expect(query).toHaveBeenCalledTimes(2);
  });

  const windowedRunStarts = () => streamWindows((request) => request.window_index === 0 || request.skip_window === 0 ? []
    : [{ type: "plan", windows: searchWindows, cursor: "first", complete: false }, { type: "window", window: searchWindows[0], status: "running", cursor: "first", complete: false }]);

  it("keeps the shown rows and URL when the panel's Stop ends a windowed Run before rows", async () => {
    const explorer = await mountExplorer(windowedLink, () => streamWindows(() => shownPage));
    const { router, store, nav, rows } = explorer;
    await settle();
    const panel = mountPanel(explorer);
    try {
      windowedRunStarts();
      store.setLogchefqlCode('level="error"');
      nav.run();
      await panel.click("Stop");
      await settle();
      expect(rows().map((row) => row._msg)).toEqual(["info"]);
      expect(router.currentRoute.value.query.q).toBe(windowedLink.q);
    } finally {
      panel.unmount();
    }
  });

  it("sends nothing for a Skip that Stop cancels while the search before it ends", async () => {
    const explorer = await mountExplorer(windowedLink, () => streamWindows(() => shownPage));
    const { router, store, nav, rows } = explorer;
    await settle();
    const panel = mountPanel(explorer);
    try {
      streamWindows((request) => request.skip_window === 0
        ? [windowRows(searchWindows[1], "after-stop"), { type: "end", complete: true }]
        : [{ type: "plan", windows: searchWindows, cursor: "first", complete: false }, { type: "window", window: searchWindows[0], status: "running", cursor: "first", complete: false }]);
      store.setLogchefqlCode('level="error"');
      nav.run();
      await panel.click("Skip to next window");
      nav.cancel();
      await settle();
      await flush();
      expect(searchRequests().filter((request) => request.skip_window !== undefined)).toEqual([]);
      expect({ rows: rows().map((row) => row._msg), query: router.currentRoute.value.query.q }).toEqual({ rows: ["info"], query: windowedLink.q });
    } finally {
      panel.unmount();
    }
  });

  it("runs a Retry after Stop until it settles, so Stop cancels it", async () => {
    const explorer = await mountExplorer(windowedLink, () => streamWindows(() => shownPage));
    const { router, store, nav, rows, isRunning } = explorer;
    await settle();
    const panel = mountPanel(explorer);
    try {
      streamWindows((request) => request.window_index === 1 ? [] : [
        { type: "plan", windows: searchWindows, cursor: "first", complete: false },
        windowRows(searchWindows[0], "error", "second"),
        { type: "window", window: searchWindows[1], status: "running", cursor: "second", complete: false },
      ]);
      store.setLogchefqlCode('level="error"');
      nav.run();
      await vi.waitFor(() => expect(rows().map((row) => row._msg)).toEqual(["error"]));
      nav.cancel();
      await settle();

      await panel.click("Retry window");
      await vi.waitFor(() => expect(vi.mocked(streamWindowedQuery).mock.lastCall?.[2]).toMatchObject({ window_index: 1 }));
      expect(isRunning()).toBe(true);
      nav.cancel();
      expect(vi.mocked(streamWindowedQuery).mock.lastCall?.[3]?.aborted).toBe(true);
      await settle();

      streamWindows(() => [windowRows(searchWindows[1], "older"), { type: "end", complete: true }]);
      await panel.click("Retry window");
      await vi.waitFor(() => expect(rows().map((row) => row._msg)).toEqual(["error", "older"]));
      await settle();
      expect(router.currentRoute.value.query.q).toBe('level="error"');
    } finally {
      panel.unmount();
    }
  });

  it("shows nothing of a windowed Run until a Skip finds its rows", async () => {
    const explorer = await mountExplorer(windowedLink, () => streamWindows(() => shownPage));
    const { router, store, nav, rows, isRunning } = explorer;
    await settle();
    const panel = mountPanel(explorer);
    try {
      windowedRunStarts();
      store.setLogchefqlCode('level="error"');
      nav.run();
      await panel.click("Skip to next window");
      await vi.waitFor(() => expect(vi.mocked(streamWindowedQuery).mock.lastCall?.[2]).toMatchObject({ skip_window: 0 }));
      await flush();
      expect(rows().map((row) => row._msg)).toEqual(["info"]);
      expect(router.currentRoute.value.query.q).toBe(windowedLink.q);
      expect(isRunning()).toBe(true);
      nav.cancel();
      await settle();
    } finally {
      panel.unmount();
    }
  });

  it.each(["fails", "is stopped"])("pages the shown windowed results after a Run that %s validating", async (outcome) => {
    const explorer = await mountExplorer(windowedLink, pagedSearch);
    const { store, nav, rows } = explorer;
    await settle();
    const panel = mountPanel(explorer);
    try {
      const validated = deferred();
      vi.mocked(logchefqlApi.validate).mockImplementation(async () => {
        await validated.done;
        return ok({ valid: false, error: { message: "bad" } }) as never;
      });
      store.setLogchefqlCode("level=");
      nav.run();
      if (outcome === "is stopped") nav.cancel();
      validated.release();
      await settle();

      await panel.click("Load older");
      await vi.waitFor(() => expect(rows().map((row) => row._msg)).toEqual(["newer", "older"]));
    } finally {
      panel.unmount();
    }
  });

  it.each([["a Run validates", 'level="error"'], ["a navigation loads", 'level="saved"']])("refuses Load older while %s, which then runs", async (pending, ran) => {
    const explorer = await mountExplorer(windowedLink, pagedSearch);
    const { router, store, nav } = explorer;
    await settle();
    const panel = mountPanel(explorer);
    try {
      const released = deferred();
      if (pending === "a Run validates") {
        vi.mocked(logchefqlApi.validate).mockImplementation(async () => {
          await released.done;
          return ok({ valid: true }) as never;
        });
        store.setLogchefqlCode(ran);
        nav.run();
      } else {
        vi.spyOn(savedQueriesApi, "resolve").mockImplementation(async () => {
          await released.done;
          return ok({ ...savedOnOtherSource, source_id: windowedSource.id, query_content: savedContent(ran) }) as never;
        });
        await router.push({ path: "/logs/explore", query: { team: "1", source: windowedLink.source, id: "42" } });
      }
      await panel.click("Load older");
      released.release();
      await vi.waitFor(() => expect(searchRequests().at(-1)?.query_text).toBe(ran));
      await settle();
      expect(searchRequests().filter((request) => request.cursor)).toEqual([]);
    } finally {
      panel.unmount();
    }
  });

  it("regenerates unchanged default SQL that a Run asks for again", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      vi.setSystemTime(idleStart);
      const native = vi.spyOn(exploreApi, "getLogs").mockReturnValue(ok(noLogs));
      const { nav, store } = await mountExplorer({ team: "1", source: String(sqlOnlySource.id) }, () => localStorage.clear());
      await settle();
      expect(store.nativeQuery).toBe(native.mock.lastCall?.[1].query_text);

      vi.setSystemTime(idleStart + idle);
      nav.run();
      await settle();
      expectSqlWindow(native.mock.lastCall?.[1], 15 * 60_000, idleStart + idle);
      vi.setSystemTime(idleStart + 2 * idle);
      nav.setWindow({ kind: "relative", spec: "1h" });
      await settle();
      expectSqlWindow(native.mock.lastCall?.[1], 3_600_000, idleStart + 2 * idle);

      const edited = `${store.nativeQuery}\n-- mine`;
      store.setNativeQuery(edited);
      nav.run();
      await settle();
      expect(native.mock.lastCall?.[1].query_text).toBe(edited);
    } finally {
      vi.useRealTimers();
    }
  });

  it.each(["echo", "edit and undo"])("runs generated SQL after an editor %s", async (change) => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      vi.setSystemTime(idleStart);
      const native = vi.spyOn(exploreApi, "getLogs").mockReturnValue(ok(noLogs));
      const { store, nav } = await mountExplorer({ team: "1", source: String(sqlOnlySource.id) }, () => localStorage.clear());
      await settle();
      const generated = store.nativeQuery;
      if (change === "edit and undo") store.setNativeQuery(`${generated} `);
      store.setNativeQuery(generated);
      vi.setSystemTime(idleStart + idle);
      nav.run();
      await settle();
      if (change === "echo") expectSqlWindow(native.mock.lastCall?.[1], 15 * 60_000, idleStart + idle);
      else expect(native.mock.lastCall?.[1].query_text).toBe(generated);
    } finally {
      vi.useRealTimers();
    }
  });

  it.each([["Save", "id", "77"], ["Share", "share", "tok2"]])("runs the default SQL a %s captured as literal SQL", async (action, parameter, value) => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      vi.setSystemTime(idleStart);
      const native = vi.spyOn(exploreApi, "getLogs").mockReturnValue(ok(noLogs));
      const explorer = await mountExplorer({ team: "1", source: String(sqlOnlySource.id) }, () => localStorage.clear());
      const { router, store, nav, saved } = explorer;
      await settle();
      const generated = store.nativeQuery;
      stubShareAndSave();
      if (action === "Share") await share(explorer);
      else await nav.recordAfter(() => saved.handleSaveQuery({
        ...saveForm, source_id: sqlOnlySource.id, query_language: "clickhouse-sql", editor_mode: "native",
        query_content: JSON.stringify({ version: 1, sourceId: sqlOnlySource.id, limit: store.limit, content: generated }),
      }), store.markSavedQuery);

      vi.setSystemTime(idleStart + idle);
      nav.run();
      await settle();
      expect(native.mock.lastCall?.[1].query_text).toBe(generated);
      expect(store.nativeQuery).toBe(generated);
      expect(router.currentRoute.value.query[parameter]).toBe(value);
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps a Share's token off a query edited while the Share was in flight", async () => {
    const explorer = await mountExplorer(evidenceA);
    const { router, store, nav, query } = explorer;
    await settle();
    stubShareAndSave();
    const shared = deferred();
    vi.mocked(exploreApi.createQueryShare).mockImplementation(async () => {
      await shared.done;
      return ok(shareForm) as never;
    });
    const sharing = share(explorer);
    await vi.waitFor(() => expect(exploreApi.createQueryShare).toHaveBeenCalled());
    store.setLogchefqlCode('edited="yes"');
    shared.release();
    await sharing;
    expect(router.currentRoute.value.query.q).toBe(evidenceA.q);

    nav.run();
    await settle();
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'edited="yes"' });
    expect(router.currentRoute.value.query).toMatchObject({ q: 'edited="yes"' });
    expect(router.currentRoute.value.query.share).toBeUndefined();
  });

  it("sends the shown run's variables with a group-by histogram", async () => {
    const { store, nav } = await mountExplorer(evidenceA);
    await settle();
    const variables = useVariableStore();
    const env = (value: string) => [{ name: "env", type: "text" as const, label: "env", inputType: "input" as const, value }];
    variables.setAllVariable(env("prod"));
    store.setLogchefqlCode('env="{{env}}"');
    nav.run();
    await settle();
    variables.setAllVariable(env("staging"));

    useExploreRuns().setGroupByField("level");
    await flush();
    expect(vi.mocked(exploreApi.getHistogramData).mock.lastCall?.[1]).toMatchObject({ group_by: "level", variables: [{ name: "env", value: "prod" }] });
  });

  it.each(["failed", "stopped"])("keeps the shown histogram after a %s Run", async (outcome) => {
    const { store, query, nav } = await mountExplorer(evidenceA, () => {
      vi.mocked(exploreApi.getHistogramData).mockReturnValue(ok({ data: [{ bucket: "2026-10-19T04:00:00Z", log_count: 3 }], granularity: "1m" }) as never);
    });
    await settle();
    const histogram = useExploreHistogramStore();
    await vi.waitFor(() => expect(histogram.histogramData).toHaveLength(1));
    query.mockImplementationOnce((_team, _source, _request, options) =>
      outcome === "failed" ? Promise.reject(new Error("Query failed")) : untilAborted(options?.signal));
    store.setLogchefqlCode('other="yes"');
    nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'other="yes"' }));
    if (outcome === "stopped") nav.cancel();
    await settle();
    expect(histogram.histogramData).toHaveLength(1);
  });

  it("fetches no histogram while the chart is hidden, then fetches the shown run's once when it opens", async () => {
    const { store, nav } = await mountExplorer(evidenceA);
    await settle();
    const runs = useExploreRuns();
    const histogram = useExploreHistogramStore();
    const fetchHistogram = vi.mocked(exploreApi.getHistogramData);
    fetchHistogram.mockReturnValue(ok({ data: [{ bucket: "2026-10-19T04:00:00Z", log_count: 3 }], granularity: "1m" }) as never);
    fetchHistogram.mockClear();

    runs.setHistogramVisible(false);
    for (const code of ['first="yes"', 'second="yes"']) {
      vi.mocked(logchefqlApi.query).mockReturnValueOnce(ok({ ...noLogs, generated_sql: `SQL for ${code}` }) as never);
      store.setLogchefqlCode(code);
      nav.run();
      await settle();
    }
    runs.setGroupByField("level");
    expect(fetchHistogram).not.toHaveBeenCalled();
    expect(histogram.histogramData).toEqual([]);

    runs.setHistogramVisible(true);
    expect(histogram.isLoadingHistogram).toBe(true);
    await flush();
    expect(histogram.histogramData).toHaveLength(1);
    expect(fetchHistogram.mock.lastCall?.[1]).toMatchObject({ query_text: 'SQL for second="yes"', group_by: "level" });

    runs.setHistogramVisible(false);
    runs.setHistogramVisible(true);
    expect(fetchHistogram).toHaveBeenCalledTimes(1);
  });

  it("clears sidebar values when a same-source link shows nothing", async () => {
    const { router, query, pinia } = await mountExplorer(evidenceA);
    await settle();
    vi.spyOn(sourcesApi, "getFieldValues").mockImplementation((_teamId, _sourceId, fieldName, fieldType) =>
      ok({ field_name: fieldName, field_type: fieldType, is_low_cardinality: false, values: [{ value: "old-location-value", count: 1 }], total_distinct: 1 }));
    const host = document.createElement("div");
    const sidebar = createApp({
      render: () => h(FieldSideBar, { fields: [{ name: "level", type: "Int64" }], expanded: true, teamId: team.id, sourceId: source.id, source }),
    }).use(pinia).use(i18n);
    sidebar.mount(host);
    try {
      await vi.waitFor(() => expect(host.textContent).toContain("old-location-value"));
      query.mockRejectedValueOnce(new Error("link query failed"));
      await router.push({ path: "/logs/explore", query: evidenceB });
      await settle();
      expect(host.textContent).not.toContain("old-location-value");
    } finally {
      sidebar.unmount();
    }
  });

  it("loads each sidebar field's values once when a source opens", async () => {
    const { nav, pinia } = await mountExplorer(evidenceA);
    await settle();
    const fieldValues = vi.spyOn(sourcesApi, "getFieldValues").mockImplementation((_teamId, _sourceId, fieldName, fieldType) =>
      ok({ field_name: fieldName, field_type: fieldType, is_low_cardinality: false, values: [], total_distinct: 0 }));
    const context = useContextStore();
    const sidebar = createApp({
      render: () => h(FieldSideBar, { fields: [{ name: "level", type: "Int64" }], expanded: true, teamId: team.id, sourceId: context.sourceId ?? undefined, source: useSourcesStore().currentSourceDetails }),
    }).use(pinia).use(i18n);
    sidebar.mount(document.createElement("div"));
    try {
      await vi.waitFor(() => expect(fieldValues).toHaveBeenCalled());
      await flush();
      fieldValues.mockClear();
      await nav.selectSource(otherSource.id);
      await vi.waitFor(() => expect(context.sourceId).toBe(otherSource.id));
      await settle();
      await flush();
      expect(fieldValues).toHaveBeenCalledTimes(1);
      expect(fieldValues.mock.lastCall?.[1]).toBe(otherSource.id);
    } finally {
      sidebar.unmount();
    }
  });

  it("records an away-finished Run when Back cancels a pending link", async () => {
    const { router, store, query, nav, rows } = await mountExplorer(evidenceA);
    await settle();
    const ran = deferred();
    query.mockImplementationOnce(async () => { await ran.done; return ok({ ...noLogs, logs: [{ msg: "slow" }] }); });
    store.setLogchefqlCode('slow="yes"');
    nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'slow="yes"' }));
    const resolved = deferred();
    vi.spyOn(savedQueriesApi, "resolve").mockImplementation(async () => {
      await resolved.done;
      return ok({ ...savedOnOtherSource, query_language: 'logchefql', editor_mode: 'builder', source_id: source.id, query_content: savedContent('saved="yes"') } satisfies ResolvedSavedQuery);
    });
    await router.push({ path: "/logs/explore", query: { team: "1", source: "3", id: "42" } });
    expect(nav.status.value).toBe("navigating");
    await router.push({ path: "/logs/library" });
    ran.release();
    await settle();
    expect(rows().map((row) => row.msg)).toEqual(["slow"]);
    router.back();
    await vi.waitFor(() => expect(nav.status.value).toBe("navigating"));
    router.back();
    await vi.waitFor(() => expect(nav.status.value).toBe("ready"));
    await flush();
    resolved.release();
    await flush();
    expect(rows().map((row) => row.msg)).toEqual(["slow"]);
    expect(query).toHaveBeenCalledTimes(2);
    expect(router.currentRoute.value.query.q).toBe('slow="yes"');
  });

  it("regenerates default SQL after a source switch away and back", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      vi.setSystemTime(idleStart);
      const native = vi.spyOn(exploreApi, "getLogs").mockReturnValue(ok(noLogs));
      const { nav } = await mountExplorer({ team: "1", source: String(sqlOnlySource.id) });
      await settle();
      await nav.selectSource(otherSource.id);
      await settle();
      vi.setSystemTime(idleStart + idle);
      await nav.selectSource(sqlOnlySource.id);
      await settle();
      expectSqlWindow(native.mock.lastCall?.[1], 15 * 60_000);
    } finally {
      vi.useRealTimers();
    }
  });

  it.each(["stopped", "failed"])("preserves shown counts and coverage after a newer Run %s before rows", async (outcome) => {
    const counts = deferred();
    const counted = { ...windowedSource, connection: { base_url: "http://logs.test", optimizer: { enabled: true, histogram_enabled: true } } };
    const explorer = await mountExplorer(windowedLink, () => {
      vi.mocked(sourcesApi.getTeamSource).mockImplementation((_teamId, sourceId) => ok(sourceId === counted.id ? counted : sourceById(sourceId)));
      vi.mocked(streamWindowedQuery).mockImplementation(async (_team, _source, request, signal, onEvent) => {
        await Promise.resolve();
        if (request.count) {
          if (request.query_text !== windowedLink.q) return untilAborted(signal);
          await counts.done;
          for (const window of searchWindows) onEvent({ type: "count", window, status: "complete", buckets: [{ bucket: window.start, log_count: 7 }], complete: false });
          onEvent({ type: "end", complete: true });
          return;
        }
        onEvent({ type: "plan", windows: searchWindows, cursor: "first", complete: false });
        if (request.query_text === windowedLink.q) {
          onEvent(windowRows(searchWindows[0], "info", "second"));
          onEvent({ type: "end", cursor: "second", complete: false });
        } else {
          onEvent({ type: "window", window: searchWindows[0], status: "running", cursor: "first", complete: false });
          if (outcome === "failed") onEvent({ type: "end", message: "search failed", complete: false });
          else await untilAborted(signal);
        }
      });
    });
    const panel = mountPanel(explorer);
    try {
      await settle();
      await vi.waitFor(() => expect(vi.mocked(streamWindowedQuery).mock.calls.some(([, , request]) => request.count)).toBe(true));
      const countSignal = vi.mocked(streamWindowedQuery).mock.calls.find(([, , request]) => request.count)?.[3];
      explorer.store.setLogchefqlCode('level="error"');
      explorer.nav.run();
      await vi.waitFor(() => expect(searchRequests()).toHaveLength(2));
      if (outcome === "stopped") explorer.nav.cancel();
      await settle();
      expect(explorer.rows().map(row => row._msg)).toEqual(["info"]);
      expect(panel.text()).toContain("Searched 1 of 2");
      expect(countSignal?.aborted).toBe(false);
      counts.release();
      await vi.waitFor(() => expect(panel.text()).toContain("14"));
      expect(panel.text()).toContain("of 14 rows");
      const failedCounts = vi.mocked(streamWindowedQuery).mock.calls.filter(([, , request]) => request.count && request.query_text !== windowedLink.q);
      expect(failedCounts).toEqual([]);
    } finally {
      counts.release();
      panel.unmount();
    }
  });

  it.each([
    ["older", "validation"], ["retry", "validation"], ["skip", "validation"],
    ["older", "stopped"], ["retry", "stopped"], ["skip", "stopped"],
    ["older", "failed"], ["retry", "failed"], ["skip", "failed"],
  ])("pages the shown run with %s after a newer Run %s", async (action, outcome) => {
    const explorer = await mountExplorer(windowedLink, () => streamWindows(request => {
      if (request.cursor || request.window_index !== undefined) return [windowRows(searchWindows[1], "older"), { type: "end", complete: true }];
      const first = windowRows(searchWindows[0], "info", "second");

      return [
        { type: "plan", windows: searchWindows, cursor: "first", complete: false },
        { type: "window", window: searchWindows[0], status: "running", cursor: "first", complete: false }, first,
        ...(action === "retry" ? [{ type: "window" as const, window: searchWindows[0], status: "partial" as const, cursor: "first", complete: false }] : []),
        ...(action === "skip" ? [{ type: "window" as const, window: searchWindows[1], status: "failed" as const, cursor: "second", complete: false }] : []),
        { type: "end", cursor: "second", complete: false },
      ];
    }));
    await settle();
    if (outcome === "validation") vi.mocked(logchefqlApi.validate).mockReturnValueOnce(ok({ valid: false, error: { code: "syntax", message: "invalid", position: { line: 1, column: 1 } } }));
    else vi.mocked(streamWindowedQuery).mockImplementationOnce(async (_team, _source, _request, signal, onEvent) => {
      onEvent({ type: "plan", windows: searchWindows, cursor: "first", complete: false });
      onEvent({ type: "window", window: searchWindows[0], status: "running", cursor: "first", complete: false });
      if (outcome === "failed") onEvent({ type: "end", message: "search failed", complete: false });
      else await untilAborted(signal);
    });
    explorer.store.setLogchefqlCode('level="error"');
    explorer.nav.run();
    if (outcome === "stopped") {
      await vi.waitFor(() => expect(searchRequests()).toHaveLength(2));
      explorer.nav.cancel();
    }
    await settle();
    const panel = mountPanel(explorer);
    try {
      if (action === "retry") await panel.click("Retry window");
      else await panel.click(action === "older" ? "Load older" : "Skip to next window");
      await vi.waitFor(() => expect(explorer.rows().map(row => row._msg)).toEqual(["info", "older"]));
      await settle();
      expect(searchRequests().at(-1)?.query_text).toBe(windowedLink.q);
      expect(explorer.router.currentRoute.value.query.q).toBe(windowedLink.q);
    } finally { panel.unmount(); }
  });

  it.each(["Save", "Share"])("restores the literal default SQL that a %s captured", async (action) => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      vi.setSystemTime(idleStart);
      const native = vi.spyOn(exploreApi, "getLogs").mockReturnValue(ok(noLogs));
      const explorer = await mountExplorer({ team: "1", source: String(sqlOnlySource.id) });
      await settle();
      const generated = explorer.store.nativeQuery;
      stubShareAndSave();
      if (action === "Share") await share(explorer);
      else await explorer.nav.recordAfter(() => explorer.saved.handleSaveQuery({
        ...saveForm, source_id: sqlOnlySource.id, query_language: "clickhouse-sql", editor_mode: "native",
        query_content: JSON.stringify({ version: 1, sourceId: sqlOnlySource.id, limit: explorer.store.limit, content: generated }),
      }), explorer.store.markSavedQuery);
      await explorer.nav.selectSource(otherSource.id);
      await settle();
      vi.setSystemTime(idleStart + idle);
      await explorer.nav.selectSource(sqlOnlySource.id);
      await settle();
      expect(native.mock.lastCall?.[1].query_text).toBe(generated);
      expect(explorer.store.showsDefaultSql).toBe(false);
    } finally { vi.useRealTimers(); }
  });

  it("disposes both sessions when Explorer unmounts during a replacement Run", async () => {
    const counted = { ...windowedSource, connection: { base_url: "http://logs.test", optimizer: { enabled: true, histogram_enabled: true } } };
    const explorer = await mountExplorer(windowedLink, () => {
      vi.mocked(sourcesApi.getTeamSource).mockImplementation((_teamId, sourceId) => ok(sourceId === counted.id ? counted : sourceById(sourceId)));
      vi.mocked(streamWindowedQuery).mockImplementation(async (_team, _source, request, signal, onEvent) => {
        await Promise.resolve();
        if (request.count || request.query_text !== windowedLink.q) return untilAborted(signal);
        onEvent({ type: "plan", windows: searchWindows, cursor: "first", complete: false });
        onEvent(windowRows(searchWindows[0], "info", "second"));
        onEvent({ type: "end", cursor: "second", complete: false });
      });
    });
    await settle();
    const counts = vi.mocked(streamWindowedQuery).mock.calls.find(([, , request]) => request.count)?.[3];
    expect(counts?.aborted).toBe(false);
    explorer.store.setLogchefqlCode('level="error"');
    explorer.nav.run();
    await vi.waitFor(() => expect(searchRequests()).toHaveLength(2));
    await explorer.router.push('/dashboards');
    expect(counts?.aborted).toBe(true);
    expect(vi.mocked(streamWindowedQuery).mock.lastCall?.[3].aborted).toBe(true);
  });
});
