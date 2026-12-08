import { describe, expect, it, vi } from "vitest";
import { createApp, defineComponent, h } from "vue";
import { teamsApi } from "@/api/teams";
import { sourcesApi } from "@/api/sources";
import { logchefqlApi } from "@/api/logchefql";
import { exploreApi } from "@/api/explore";
import { savedQueriesApi } from "@/api/savedQueries";
import { useTeamsStore } from "@/stores/teams";
import { useContextStore } from "@/stores/context";
import { useSourcesStore } from "@/stores/sources";
import { epochMs, type TimeWindow } from "@/utils/timeWindow";
import { i18n } from "@/i18n";
import FieldSideBar from "@/components/field-sidebar/FieldSideBar.vue";
import { useExplorerNavigator } from "../useExplorerNavigator";
import {
  useExplorerNavigatorSuite,
  ok, team, source, otherSource, sqlOnlySource, otherTeam, otherTeamSource, offlineSource, sourceById, sourcesOfTeam, savedOnOtherSource, savedContent, shareOnOtherSource, shareForm, saveForm, savedFromForm, noLogs, listFailure, untilAborted, deferred, evidenceA, evidenceB,
} from "@/test/explorerNavigator";

vi.mock("@/api/windowed", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/api/windowed")>();
  return { ...actual, streamWindowedQuery: vi.fn(actual.streamWindowedQuery) };
});

describe("Explorer history navigation", () => {
  const { mountExplorer, flush, settle, expectOneRun, expectNoRun, openWithRows, share, save, stubShareAndSave, expectSqlWindow, idleStart, idle } = useExplorerNavigatorSuite();
  type Mounted = Awaited<ReturnType<typeof mountExplorer>>;

  it.each([
    ["window", (nav: ReturnType<typeof useExplorerNavigator>) => nav.setWindow({ kind: "relative", spec: "1h" })],
    ["limit", (nav: ReturnType<typeof useExplorerNavigator>) => nav.setLimit(500)],
  ])("replays the in-flight query on a %s change without marking it successful early", async (_change, change) => {
    const { router, store, query, nav, rows } = await openWithRows();
    await settle();
    const response = deferred();
    query.mockImplementationOnce(async () => {
      await response.done;
      return ok(noLogs);
    });
    store.setLogchefqlCode('service="cart"');
    nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'service="cart"' }));
    expect(rows()).toEqual([{ msg: "A" }]);
    expect(router.currentRoute.value.query.q).toBe(evidenceA.q);
    store.setLogchefqlCode('service="cart" and');
    await expectOneRun(query, async () => change(nav));
    response.release();
    await flush();

    expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'service="cart"' });
    expect(router.currentRoute.value.query.q).toBe('service="cart"');
    expect(store.logchefqlCode).toBe('service="cart" and');
  });

  it("replays the opened query when its first execution fails and the editor has unrun text", async () => {
    const { store, query, nav, banner } = await mountExplorer(evidenceA, () => {
      vi.mocked(logchefqlApi.query).mockRejectedValueOnce(new Error("Query failed"));
    });
    await settle();
    expect(banner()).toContain("Query failed");
    store.setLogchefqlCode('level="error" and');
    await expectOneRun(query, async () => nav.setWindow({ kind: "relative", spec: "1h" }));
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: evidenceA.q });
    expect(store.logchefqlCode).toBe('level="error" and');
  });

  it("replays the last-run native query even after an unrun mode change", async () => {
    const { router, store, query, nav } = await mountExplorer(evidenceA);
    await settle();
    const native = vi.spyOn(exploreApi, "getLogs").mockReturnValue(ok(noLogs) as never);
    store.setActiveMode("native");
    store.setNativeQuery("SELECT 1");
    await nav.run();
    await settle();
    store.setNativeQuery("SELECT broken");
    store.setActiveMode("logchefql");
    store.setLogchefqlCode('invalid="draft" and');
    const before = query.mock.calls.length;
    nav.setWindow({ kind: "relative", spec: "1h" });
    await settle();
    expect(native).toHaveBeenCalledTimes(2);
    expect(native.mock.lastCall?.[1]).toMatchObject({ query_text: "SELECT 1" });
    expect(query).toHaveBeenCalledTimes(before);
    expect(router.currentRoute.value.query).toMatchObject({ mode: "native", sql: "SELECT 1", t: "1h" });
    expect(router.currentRoute.value.query.q).toBeUndefined();
    expect(store.activeMode).toBe("logchefql");
    expect(store.nativeQuery).toBe("SELECT broken");
    expect(store.logchefqlCode).toBe('invalid="draft" and');
  });

  it("runs New query once and replaces the URL with its defaults", async () => {
    const { router, store, query, nav } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));

    await expectOneRun(query, async () => nav.newQuery());
    expect(store.logchefqlCode).toBe("");
    expect(router.currentRoute.value.query).toMatchObject({ q: "", t: "15m", limit: "100" });

    router.back();
    await vi.waitFor(() => expect(router.currentRoute.value.query.q).toBe('draft="yes"'));
  });

  it("opens the URL again on Retry after it failed to open", async () => {
    const { router, query, nav } = await mountExplorer({ share: "tok" }, () => {
      vi.spyOn(exploreApi, "getQueryShare")
        .mockRejectedValueOnce({ status: "error", message: "Share service is down", error_type: "ServerError" })
        .mockReturnValue(ok(shareOnOtherSource) as never);
    });
    expect(nav.status.value).toBe("error");

    await expectOneRun(query, () => nav.retry());
    expect(nav.status.value).toBe("ready");
    expect(nav.error.value).toBeNull();
    expect(router.currentRoute.value.query).toMatchObject({ source: String(otherSource.id), share: "tok" });
  });

  it("applies a window chosen while a team pick loads to that team", async () => {
    const { router, store, query, nav } = await mountExplorer();
    await settle();
    const teamLoaded = deferred();
    vi.mocked(sourcesApi.listTeamSources).mockImplementation(async (teamId: number) => {
      if (teamId === otherTeam.id) await teamLoaded.done;
      return ok(sourcesOfTeam(teamId)) as never;
    });

    await expectOneRun(query, async () => {
      const picking = nav.selectTeam(otherTeam.id);
      await vi.waitFor(() => expect(sourcesApi.listTeamSources).toHaveBeenCalledWith(otherTeam.id, expect.objectContaining({ signal: expect.any(AbortSignal) })));
      expect(nav.status.value).toBe("navigating");
      nav.setWindow({ kind: "relative", spec: "1h" });
      teamLoaded.release();
      await picking;
      await vi.waitFor(() => expect(store.sourceId).toBe(otherTeamSource.id));
    });
    expect(nav.status.value).toBe("ready");
    expect(router.currentRoute.value.query).toMatchObject({ team: String(otherTeam.id), source: String(otherTeamSource.id), t: "1h" });
  });

  it.each([
    ["the server rejects it", () => vi.spyOn(savedQueriesApi, "resolve").mockRejectedValue({ status: "error", message: "Saved query not found", error_type: "NotFoundError" })],
    ["its content is not JSON", () => vi.spyOn(savedQueriesApi, "resolve").mockReturnValue(ok({ ...savedOnOtherSource, query_content: "{broken" }) as never)],
  ])("keeps the shown query when a saved query fails to open because %s", async (_reason, stub) => {
    const { router, store, query, nav } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));
    stub();

    await expectNoRun(query, () => nav.openSavedQuery({ id: 42, source_id: otherSource.id }));
    expect(nav.status.value).toBe("ready");
    expect(nav.error.value).toBeNull();
    expect(store.sourceId).toBe(source.id);
    expect(store.logchefqlCode).toBe(evidenceA.q);
    expect(router.currentRoute.value.query).toMatchObject(evidenceA);
    expect(router.currentRoute.value.query.id).toBeUndefined();
  });

  it("keeps the shown query and restores its URL when the linked team's sources fail to load", async () => {
    const { router, store, query, nav } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));
    vi.mocked(sourcesApi.listTeamSources).mockImplementation((teamId: number) =>
      teamId === otherTeam.id ? Promise.reject(listFailure) : (ok(sourcesOfTeam(teamId)) as never),
    );
    const link = { team: String(otherTeam.id), source: String(otherTeamSource.id), q: 'a="b"', t: "1h" };

    await expectNoRun(query, () => router.push({ path: "/logs/explore", query: link }));
    expect(router.currentRoute.value.query).toMatchObject(evidenceA);
    expect(nav.status.value).toBe("ready");
    expect(store.sourceId).toBe(source.id);
    expect(store.logchefqlCode).toBe(evidenceA.q);
  });

  it("shows the error and keeps the link when the first team's sources fail to load", async () => {
    const { router, query, nav } = await mountExplorer(evidenceA, () => {
      vi.mocked(sourcesApi.listTeamSources).mockRejectedValue(listFailure);
    });
    expect(nav.status.value).toBe("error");
    expect(nav.error.value).toBe(listFailure.message);
    expect(router.currentRoute.value.query).toEqual(evidenceA);
    expect(query).not.toHaveBeenCalled();
  });

  it("clears a failed query's error when the next link opens", async () => {
    const { router, query, banner } = await mountExplorer();
    await settle();
    query.mockRejectedValueOnce(new Error("Connection reset"));
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));
    expect(banner()).toContain("Connection reset");

    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceB }));
    expect(banner()).toBeNull();
  });

  it("drops an older query's late results when a link on the same source runs nothing", async () => {
    const { router, store, query, isRunning, rows } = await mountExplorer();
    await settle();
    const response = deferred();
    query.mockImplementationOnce(async () => {
      await response.done;
      return ok({ ...noLogs, logs: [{ msg: "evidence A" }] }) as never;
    });
    await router.push({ path: "/logs/explore", query: evidenceA });
    await vi.waitFor(() => expect(isRunning()).toBe(true));

    await router.push({ path: "/logs/explore", query: { team: "1", source: "3", mode: "native", sql: "" } });
    await vi.waitFor(() => expect(store.activeMode).toBe("native"));
    response.release();
    await settle();
    expect(rows()).toEqual([]);
  });

  it("opens a link to the source another page picked while Explorer stayed open", async () => {
    const { router, store, query } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));
    useContextStore().selectSource(otherSource.id);
    const link = { ...store.urlQueryParameters };
    expect(link.source).toBe(String(otherSource.id));

    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: link }));
    expect(query.mock.lastCall?.[1]).toBe(otherSource.id);
  });

  it("keeps an edited saved query selected so Update remains available", async () => {
    const { store, query, nav, saved } = await mountExplorer();
    await settle();
    vi.spyOn(savedQueriesApi, "resolve").mockReturnValue(ok({ ...savedOnOtherSource, query_content: savedContent('picked="yes"') }) as never);
    await expectOneRun(query, () => nav.openSavedQuery({ id: 42, source_id: otherSource.id }));
    expect(saved.isEditingExistingQuery.value).toBe(true);

    store.setLogchefqlCode('picked="edited"');
    expect(saved.isEditingExistingQuery.value).toBe(true);
    expect(store.selectedQueryId).toBe('42');
    expect(store.hasDivergedFromSavedQuery).toBe(true);
  });

  it("records an edited saved Run inline while keeping Update available until an inline URL opens", async () => {
    const { router, store, query, nav, saved } = await mountExplorer();
    await settle();
    vi.spyOn(savedQueriesApi, "resolve").mockReturnValue(ok({ ...savedOnOtherSource, query_content: savedContent('picked="yes"') }) as never);
    await expectOneRun(query, () => nav.openSavedQuery({ id: 42, source_id: otherSource.id }));
    store.setLogchefqlCode('picked="edited"');
    await expectOneRun(query, async () => nav.run());
    expect(router.currentRoute.value.query).toMatchObject({ mode: "logchefql", q: 'picked="edited"', limit: "50", t: "1h" });
    expect(router.currentRoute.value.query.id).toBeUndefined();
    expect(store.selectedQueryId).toBe("42");
    expect(saved.isEditingExistingQuery.value).toBe(true);
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceB }));
    router.back();
    await vi.waitFor(() => expect(store.logchefqlCode).toBe('picked="edited"'));
    expect(store.selectedQueryId).toBeNull();
  });

  it("updates the selected query with the editor text and clears its modified state", async () => {
    const { store, query, nav, saved } = await mountExplorer();
    await settle();
    const original = { ...savedOnOtherSource, query_content: savedContent('picked="yes"') };
    vi.spyOn(savedQueriesApi, "resolve").mockReturnValue(ok(original) as never);
    vi.spyOn(savedQueriesApi, "list").mockReturnValue(ok([]) as never);
    const update = vi.spyOn(savedQueriesApi, "update").mockImplementation((_id, data) => ok({ ...original, ...data }) as never);
    await expectOneRun(query, () => nav.openSavedQuery({ id: 42, source_id: otherSource.id }));
    store.setLogchefqlCode('picked="updated"');
    const content = savedContent('picked="updated"');
    const result = await nav.recordAfter(() => saved.handleSaveQuery({ ...saveForm, source_id: otherSource.id, query_content: content }), store.markSavedQuery);
    expect(update).toHaveBeenCalledWith("42", expect.objectContaining({ query_content: content }));
    expect(result?.id).toBe(42);
    expect(store.selectedQueryId).toBe("42");
    expect(store.hasDivergedFromSavedQuery).toBe(false);
  });

  it("detects edits after Save as new and records their Run inline", async () => {
    const explorer = await mountExplorer();
    const { router, store, query, nav } = explorer;
    await settle();
    stubShareAndSave();
    store.setLogchefqlCode('saved="yes"');
    await save(explorer);
    expect(store.selectedQueryId).toBe("77");
    expect(store.hasDivergedFromSavedQuery).toBe(false);
    store.setLogchefqlCode('saved="edited"');
    expect(store.hasDivergedFromSavedQuery).toBe(true);
    expect(store.selectedQueryId).toBe("77");
    await expectOneRun(query, async () => nav.run());
    expect(router.currentRoute.value.query.q).toBe('saved="edited"');
    expect(router.currentRoute.value.query.id).toBeUndefined();
    expect(store.selectedQueryId).toBe("77");
  });

  it("keeps a removed team source out of a navigation that was resolving it", async () => {
    const { router, store, query, nav, toastError } = await mountExplorer();
    await settle();
    const sources = useSourcesStore();
    router.addRoute({ path: "/manage", component: defineComponent({ render: () => null }) });
    await router.push({ path: "/manage", query: { team: "1", source: "3" } });
    const removal = deferred();
    vi.spyOn(teamsApi, "removeTeamSource").mockImplementation(async () => {
      await removal.done;
      return ok(null) as never;
    });
    const removing = useTeamsStore().removeTeamSource(1, 4);
    const oldDetails = deferred();
    vi.mocked(sourcesApi.getTeamSource).mockImplementation(async (_team, id) => {
      if (id === 4) await oldDetails.done;
      return ok(sourceById(id)) as never;
    });
    await router.push({ path: "/logs/explore", query: { team: "1", source: "4" } });
    await vi.waitFor(() => expect(sourcesApi.getTeamSource).toHaveBeenCalledWith(1, 4, expect.anything()));
    vi.mocked(sourcesApi.listTeamSources).mockReturnValue(ok([source, sqlOnlySource]) as never);
    removal.release();
    await removing;
    await vi.waitFor(() => expect(sources.teamSources.some(s => s.id === 4)).toBe(false));
    const queriesBefore = query.mock.calls.length;
    oldDetails.release();
    await vi.waitFor(() => expect(nav.status.value).toBe("ready"));
    await settle();
    expect(query).toHaveBeenCalledTimes(queriesBefore);
    expect(toastError).toHaveBeenCalledTimes(1);
    expect({
      path: router.currentRoute.value.path,
      selected: store.sourceId,
      cached: sources.teamSources.map(s => s.id),
      queried: query.mock.lastCall?.[1],
    }).toEqual({ path: "/logs/explore", selected: source.id, cached: [source.id, sqlOnlySource.id], queried: source.id });
  });

  it("fetches a disconnected pick once, then retries it on the next navigation", async () => {
    const { router, store, query, nav } = await mountExplorer(undefined, () => {
      vi.mocked(sourcesApi.listTeamSources).mockImplementation(teamId => ok(teamId === team.id ? [source, otherSource, offlineSource] : sourcesOfTeam(teamId)));
    });
    await settle();
    const details = vi.mocked(sourcesApi.getTeamSource);
    details.mockClear();
    const before = query.mock.calls.length;
    await nav.selectSource(offlineSource.id);
    await vi.waitFor(() => expect(store.sourceId).toBe(offlineSource.id));
    await new Promise(resolve => setImmediate(resolve));
    expect(details).toHaveBeenCalledTimes(1);
    expect(query).toHaveBeenCalledTimes(before);
    details.mockImplementation((_team, id) => ok({ ...sourceById(id), is_connected: true }));
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: { team: "1", source: String(offlineSource.id), q: 'retry="yes"' } }));
    expect(details).toHaveBeenCalledTimes(2);
  });

  it("loads only the requested team's metadata with empty localStorage", async () => {
    const { query } = await mountExplorer({ team: String(otherTeam.id), source: String(otherTeamSource.id), q: 'first="yes"' }, () => localStorage.clear());
    await settle();
    expect({ lists: vi.mocked(sourcesApi.listTeamSources).mock.calls.length, details: vi.mocked(sourcesApi.getTeamSource).mock.calls.length }).toEqual({ lists: 1, details: 1 });
    expect(sourcesApi.listTeamSources).toHaveBeenCalledWith(otherTeam.id, expect.objectContaining({ signal: expect.any(AbortSignal) }));
    expect(sourcesApi.getTeamSource).toHaveBeenCalledWith(otherTeam.id, otherTeamSource.id, expect.anything());
    expect(query).toHaveBeenCalledTimes(1);
  });

  it("makes no metadata request on a same-source Back or Forward, one on a source pick and two on a team pick", async () => {
    const { router, query, nav } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceB }));
    const metadataRequests = async (navigate: () => Promise<unknown>) => {
      const [lists, details] = [vi.mocked(sourcesApi.listTeamSources).mock.calls.length, vi.mocked(sourcesApi.getTeamSource).mock.calls.length];
      await expectOneRun(query, navigate);
      return [vi.mocked(sourcesApi.listTeamSources).mock.calls.length - lists, vi.mocked(sourcesApi.getTeamSource).mock.calls.length - details];
    };

    expect(await metadataRequests(async () => {
      router.back();
      await vi.waitFor(() => expect(router.currentRoute.value.query.q).toBe(evidenceA.q));
    })).toEqual([0, 0]);
    expect(await metadataRequests(async () => {
      router.forward();
      await vi.waitFor(() => expect(router.currentRoute.value.query.q).toBe(evidenceB.q));
    })).toEqual([0, 0]);
    expect(await metadataRequests(() => nav.selectSource(otherSource.id))).toEqual([0, 1]);
    expect(await metadataRequests(() => nav.selectTeam(otherTeam.id))).toEqual([1, 1]);
  });

  it("fetches a team for another page after a navigation to that team was superseded", async () => {
    const { router, store } = await mountExplorer();
    await settle();
    const teamLoaded = deferred();
    vi.mocked(sourcesApi.listTeamSources).mockImplementation(async (teamId: number) => {
      if (teamId === otherTeam.id) await teamLoaded.done;
      return ok(sourcesOfTeam(teamId)) as never;
    });
    void router.push({ path: "/logs/explore", query: { team: String(otherTeam.id) } });
    await vi.waitFor(() => expect(sourcesApi.listTeamSources).toHaveBeenCalledWith(otherTeam.id, expect.objectContaining({ signal: expect.any(AbortSignal) })));
    await router.push({ path: "/logs/explore", query: { team: "1", source: String(otherSource.id) } });
    teamLoaded.release();
    await flush();
    await settle();
    expect(sourcesApi.getTeamSource).not.toHaveBeenCalledWith(otherTeam.id, otherTeamSource.id, expect.anything());
    expect(store.sourceId).toBe(otherSource.id);

    vi.mocked(sourcesApi.getTeamSource).mockImplementation(
      (_teamId: number, sourceId: number) => ok(sourceId === otherTeamSource.id ? { ...otherTeamSource, is_connected: false } : sourceById(sourceId)) as never,
    );
    const [lists, details] = [vi.mocked(sourcesApi.listTeamSources).mock.calls.length, vi.mocked(sourcesApi.getTeamSource).mock.calls.length];
    useContextStore().selectTeam(otherTeam.id);

    await vi.waitFor(() => expect(useSourcesStore().currentSourceDetails?.is_connected).toBe(false));
    expect(vi.mocked(sourcesApi.listTeamSources).mock.calls.length - lists).toBe(1);
    expect(vi.mocked(sourcesApi.getTeamSource).mock.calls.length - details).toBe(1);
  });

  it.each([["Share", share], ["Save", save]])("ignores a %s while a navigation loads, and the navigation still opens", async (_action, act) => {
    const explorer = await mountExplorer();
    const { router, store, nav } = explorer;
    await settle();
    const [createShare, createSaved] = stubShareAndSave();
    const detailsLoaded = deferred();
    vi.mocked(sourcesApi.getTeamSource).mockImplementation(async (_teamId: number, sourceId: number) => {
      if (sourceId === otherSource.id) await detailsLoaded.done;
      return ok(sourceById(sourceId)) as never;
    });

    await router.push({ path: "/logs/explore", query: { team: "1", source: String(otherSource.id) } });
    expect(nav.status.value).toBe("navigating");
    await act(explorer);
    detailsLoaded.release();

    await vi.waitFor(() => expect(store.sourceId).toBe(otherSource.id));
    await settle();
    expect(router.currentRoute.value.query).toMatchObject({ source: String(otherSource.id), mode: "logchefql" });
    expect(createShare).not.toHaveBeenCalled();
    expect(createSaved).not.toHaveBeenCalled();

    await act(explorer);
    expect(router.currentRoute.value.query).toMatchObject({ source: String(otherSource.id), ...(act === share ? { share: "tok2" } : { id: "77" }) });
  });

  it.each([["Share", share, "createQueryShare"], ["Save", save, "create"]] as const)(
    "drops a %s that returns after a navigation started",
    async (_action, act, method) => {
      const explorer = await mountExplorer();
      const { router, store, query } = explorer;
      await settle();
      stubShareAndSave();
      const response = deferred();
      const api = method === "createQueryShare" ? vi.mocked(exploreApi.createQueryShare) : vi.mocked(savedQueriesApi.create);
      api.mockImplementation(async () => {
        await response.done;
        return ok(method === "createQueryShare" ? shareForm : savedFromForm) as never;
      });

      const acting = act(explorer);
      await vi.waitFor(() => expect(api).toHaveBeenCalled());
      await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceB }));
      response.release();
      await acting;
      await settle();

      expect(router.currentRoute.value.query).toEqual({ ...evidenceB, limit: "100" });
      expect(store.activeShareToken).toBeNull();
      expect(store.selectedQueryId).toBeNull();
    },
  );

  it("records a Share that returns after a Run it overlapped", async () => {
    const explorer = await mountExplorer();
    const { router, store, nav, query } = explorer;
    await settle();
    stubShareAndSave();
    const ran = deferred();
    query.mockImplementation(async () => {
      await ran.done;
      return ok(noLogs) as never;
    });
    const shared = deferred();
    vi.mocked(exploreApi.createQueryShare).mockImplementation(async () => {
      await shared.done;
      return ok(shareForm) as never;
    });
    store.setLogchefqlCode('ran="yes"');

    const running = nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'ran="yes"' }));
    const sharing = share(explorer);
    await vi.waitFor(() => expect(exploreApi.createQueryShare).toHaveBeenCalled());
    ran.release();
    await running;
    await vi.waitFor(() => expect(router.currentRoute.value.query.q).toBe('ran="yes"'));
    await settle();
    shared.release();

    expect(await sharing).toMatchObject(shareForm);
    expect(router.currentRoute.value.query).toMatchObject({ share: shareForm.token });
  });

  it("records a Share that returns after Stop cancelled the running query", async () => {
    const explorer = await mountExplorer();
    const { router, store, nav, query } = explorer;
    await settle();
    stubShareAndSave();
    const ran = deferred();
    query.mockImplementationOnce(async () => {
      await ran.done;
      return ok(noLogs) as never;
    });
    const shared = deferred();
    vi.mocked(exploreApi.createQueryShare).mockImplementation(async () => {
      await shared.done;
      return ok(shareForm) as never;
    });
    store.setLogchefqlCode('stopped="yes"');

    const running = nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'stopped="yes"' }));
    const sharing = share(explorer);
    await vi.waitFor(() => expect(exploreApi.createQueryShare).toHaveBeenCalled());
    await nav.cancel();
    shared.release();

    expect(await sharing).toMatchObject(shareForm);
    expect(router.currentRoute.value.query).toMatchObject({ share: shareForm.token });
    ran.release();
    await running;
  });

  it("holds the editor while a Run validates, and runs only the text it validated", async () => {
    const { router, store, query, nav, isRunning } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));
    const validation = deferred();
    vi.mocked(logchefqlApi.validate).mockImplementation(async () => {
      await validation.done;
      return ok({ valid: true }) as never;
    });
    store.setLogchefqlCode('validated="yes"');

    await expectOneRun(query, async () => {
      nav.run();
      await vi.waitFor(() => expect(logchefqlApi.validate).toHaveBeenCalled());
      expect(isRunning()).toBe(true);
      // A field click edits the query without the editor.
      store.setLogchefqlCode('validated="yes" and');
      validation.release();
    });
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'validated="yes"' });
    expect(router.currentRoute.value.query.q).toBe('validated="yes"');
    expect(store.logchefqlCode).toBe('validated="yes" and');
  });

  it.each([
    ["New query", ({ nav }: Mounted) => nav.newQuery()],
    ["a window change", ({ nav }: Mounted) => nav.setWindow({ kind: "relative", spec: "1h" })],
    ["a link", ({ router }: Mounted) => router.push({ path: "/logs/explore", query: evidenceB })],
  ])("clears an invalid Run's error after %s", async (_next, next) => {
    const explorer = await mountExplorer();
    const { router, store, query, nav, banner } = explorer;
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));
    vi.mocked(logchefqlApi.validate).mockReturnValue(
      ok({ valid: false, error: { code: "PARSE_ERROR", message: "Missing boolean operator" } }) as never,
    );
    store.setLogchefqlCode('level="error" service="x"');
    await expectNoRun(query, async () => nav.run());
    expect(banner()).toBe("Missing boolean operator");

    await expectOneRun(query, async () => next(explorer));
    expect(banner()).toBeNull();
  });

  it.each([
    ["window", (nav: ReturnType<typeof useExplorerNavigator>) => nav.setWindow({ kind: "relative", spec: "1h" })],
    ["zoom", (nav: ReturnType<typeof useExplorerNavigator>) => nav.setWindow({ kind: "absolute", start: epochMs(1792346400000), end: epochMs(1792350000000) })],
    ["limit", (nav: ReturnType<typeof useExplorerNavigator>) => nav.setLimit(500)],
  ])("filters sidebar values with executed text after a %s change", async (_change, change) => {
    const { store, query, nav, pinia } = await mountExplorer(evidenceA);
    await settle();
    const fieldValues = vi.spyOn(sourcesApi, "getFieldValues").mockImplementation(
      (_teamId, _sourceId, fieldName, fieldType) => ok({ field_name: fieldName, field_type: fieldType, is_low_cardinality: false, values: [], total_distinct: 0 }),
    );
    const sidebar = createApp({
      render: () => h(FieldSideBar, { fields: [{ name: "level", type: "Int64" }], expanded: true, teamId: team.id, sourceId: source.id, source }),
    }).use(pinia).use(i18n);
    sidebar.mount(document.createElement("div"));
    try {
      await vi.waitFor(() => expect(fieldValues).toHaveBeenCalledTimes(1));
      fieldValues.mockClear();
      store.setLogchefqlCode('level="error" and');
      await expectOneRun(query, async () => change(nav));
      await vi.waitFor(() => expect(fieldValues).toHaveBeenCalledTimes(1));
      expect(fieldValues.mock.lastCall?.slice(8, 10)).toEqual(["logchefql", evidenceA.q]);
      expect(store.logchefqlCode).toBe('level="error" and');

      fieldValues.mockClear();
      store.setActiveMode("native");
      store.setNativeQuery("SELECT broken");
      await expectOneRun(query, async () => change(nav));
      await vi.waitFor(() => expect(fieldValues).toHaveBeenCalledTimes(1));
      expect(fieldValues.mock.lastCall?.slice(8, 10)).toEqual(["logchefql", evidenceA.q]);
    } finally {
      sidebar.unmount();
    }
  });

  it("loads each shown field's values once per navigation and once per Run", async () => {
    const { router, store, query, nav, pinia } = await mountExplorer();
    const fieldValues = vi.spyOn(sourcesApi, "getFieldValues").mockImplementation(
      async (_teamId, _sourceId, fieldName, fieldType) =>
        ({ status: "success", data: { field_name: fieldName, field_type: fieldType, is_low_cardinality: false, values: [], total_distinct: 0 } }) as never,
    );
    const sidebar = createApp({
      render: () => h(FieldSideBar, { fields: [{ name: "level", type: "Int64" }], expanded: true, teamId: team.id, sourceId: store.sourceId ?? undefined }),
    }).use(pinia).use(i18n);
    sidebar.mount(document.createElement("div"));
    try {
      await settle();
      const loads = async (navigate: () => Promise<unknown>) => {
        const before = fieldValues.mock.calls.length;
        await expectOneRun(query, navigate);
        await new Promise((resolve) => setTimeout(resolve, 10));
        return fieldValues.mock.calls.length - before;
      };

      expect(await loads(() => router.push({ path: "/logs/explore", query: evidenceA }))).toBe(1);
      store.setLogchefqlCode('level="warn"');
      expect(await loads(async () => nav.run())).toBe(1);
    } finally {
      sidebar.unmount();
    }
  });

  it("generates default SQL from the window its Run sends after an idle tab", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      vi.setSystemTime(idleStart);
      const native = vi.spyOn(exploreApi, "getLogs").mockReturnValue(ok(noLogs));
      const { nav } = await mountExplorer({ team: "1", source: String(sqlOnlySource.id), mode: "native", sql: "", t: "15m" });
      await settle();
      expect(native).not.toHaveBeenCalled();

      vi.setSystemTime(idleStart + idle);
      await nav.run();
      await settle();
      expect(native).toHaveBeenCalledTimes(1);
      expectSqlWindow(native.mock.lastCall?.[1], 15 * 60_000, idleStart + idle);
    } finally {
      vi.useRealTimers();
    }
  });

  // A panel's SQL runs unchanged here: the server renders its macros from the
  // run's window, zone and interval, and a macro is never asked for as a variable.
  it("sends the macro inputs with a SQL run and asks for no macro as a variable", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      vi.setSystemTime(idleStart);
      const native = vi.spyOn(exploreApi, "getLogs").mockReturnValue(ok(noLogs));
      const sql = "SELECT toStartOfInterval(timestamp, {{__interval}}, {{__timezone}}) AS t, count() AS n FROM logs WHERE {{__time_filter}} GROUP BY t";
      const { nav } = await mountExplorer({ team: "1", source: String(sqlOnlySource.id), mode: "native", sql, t: "7d" });
      await nav.run();
      await settle();
      const request = native.mock.lastCall?.[1];
      // 7 days at about 100 buckets is 6048 s, and the next window up is 2h.
      expect(request).toMatchObject({ query_text: sql, interval: "2h" });
      expect(Date.parse(request?.end_time ?? "") - Date.parse(request?.start_time ?? "")).toBe(7 * 86_400_000);
      expect(request?.timezone).toBeTruthy();
      expect(request?.variables).toBeUndefined();
    } finally {
      vi.useRealTimers();
    }
  });

  it.each([
    ["a relative window", { kind: "relative", spec: "1h" } as TimeWindow, idleStart + idle, 3_600_000],
    ["a zoom", { kind: "absolute", start: epochMs(idleStart - 600_000), end: epochMs(idleStart - 300_000) } as TimeWindow, idleStart - 300_000, 300_000],
  ])("regenerates the default SQL that ran over %s chosen after an idle tab", async (_change, window, end, span) => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      vi.setSystemTime(idleStart);
      const native = vi.spyOn(exploreApi, "getLogs").mockReturnValue(ok(noLogs));
      const { router, nav } = await mountExplorer({ team: "1", source: String(sqlOnlySource.id) }, () => localStorage.clear());
      await settle();
      expectSqlWindow(native.mock.lastCall?.[1], 15 * 60_000);

      vi.setSystemTime(idleStart + idle);
      nav.setWindow(window);
      await settle();
      expect(native).toHaveBeenCalledTimes(2);
      expectSqlWindow(native.mock.lastCall?.[1], span, end);
      expect(router.currentRoute.value.query.sql).toBe(native.mock.lastCall?.[1].query_text);
    } finally {
      vi.useRealTimers();
    }
  });

  it.each(["failed", "stopped"])("replays a %s same-source link's own query on a window change", async (outcome) => {
    const { router, store, query, nav } = await mountExplorer(evidenceA);
    await settle();
    query.mockImplementationOnce((_team, _source, _request, options) =>
      outcome === "failed" ? Promise.reject(new Error("Query failed")) : untilAborted(options?.signal));
    await router.push({ path: "/logs/explore", query: evidenceB });
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: evidenceB.q }));
    if (outcome === "stopped") await nav.cancel();
    await settle();

    await expectOneRun(query, async () => nav.setWindow({ kind: "relative", spec: "1h" }));
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: evidenceB.q });
    expect(router.currentRoute.value.query).toMatchObject({ q: evidenceB.q, t: "1h" });
    expect(store.logchefqlCode).toBe(evidenceB.q);
  });
});
