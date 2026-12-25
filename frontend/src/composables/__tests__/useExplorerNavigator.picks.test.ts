import { describe, expect, it, vi } from "vitest";
import { teamsApi } from "@/api/teams";
import { sourcesApi } from "@/api/sources";
import { logchefqlApi } from "@/api/logchefql";
import { exploreApi } from "@/api/explore";
import { savedQueriesApi } from "@/api/savedQueries";
import { useTeamsStore } from "@/stores/teams";
import { useContextStore } from "@/stores/context";
import { useSourcesStore } from "@/stores/sources";
import { useSavedViewsStore } from "@/stores/savedViews";
import { epochMs } from "@/utils/timeWindow";
import { i18n } from "@/i18n";
import { useExplorerNavigator } from "../useExplorerNavigator";
import {
  useExplorerNavigatorSuite,
  ok, team, source, otherSource, sqlOnlySource, otherTeam, otherTeamSource, offlineSource, sourceById, sourcesOfTeam, savedOnOtherSource, savedContent, shareOnOtherSource, noLogs, untilAborted, deferred, evidenceA, evidenceB, evidenceOther, setSavedViewList,
} from "@/test/explorerNavigator";

vi.mock("@/api/windowed", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/api/windowed")>();
  return { ...actual, streamWindowedQuery: vi.fn(actual.streamWindowedQuery) };
});

describe("Explorer history navigation", () => {
  const { mountExplorer, unmountExplorer, flush, settle, savedView, expectOpen, expectOneRun, expectNoRun, raceAndOutwait, openWithRows } = useExplorerNavigatorSuite();

  it("retries invalidated metadata before requesting source details", async () => {
    const { nav, query } = await mountExplorer(evidenceA);
    await settle();
    const ready = deferred();
    vi.mocked(sourcesApi.listTeamSources)
      .mockImplementationOnce(async () => { await ready.done; return ok([otherTeamSource]); })
      .mockImplementation(teamId => ok(teamId === otherTeam.id ? [] : sourcesOfTeam(teamId)));
    await nav.selectTeam(otherTeam.id);
    await vi.waitFor(() => expect(sourcesApi.listTeamSources).toHaveBeenCalledWith(otherTeam.id, expect.anything()));
    useSourcesStore().invalidateTeamSources();
    ready.release();
    await vi.waitFor(() => expect(nav.status.value).toBe("ready"));
    expect(sourcesApi.getTeamSource).not.toHaveBeenCalledWith(otherTeam.id, otherTeamSource.id, expect.anything());
    expect(useContextStore().teamId).toBe(otherTeam.id);
    expect(useContextStore().sourceId).toBeNull();
    expect(query).toHaveBeenCalledTimes(1);
  });

  it("replaces a failed mid-session link with the shown URL without a run or history entry", async () => {
    const { router, store, nav, query } = await mountExplorer(evidenceA);
    await settle();
    await nav.selectTeam(otherTeam.id);
    await settle();
    const shown = { ...router.currentRoute.value.query };
    const before = query.mock.calls.length;
    const replace = vi.spyOn(router, "replace");
    vi.spyOn(savedQueriesApi, "resolve").mockRejectedValue({ status: "error", message: "Saved query not found", error_type: "NotFoundError" });
    await router.push({ path: "/logs/explore", query: { team: "1", source: "3", id: "999999" } });
    await flush();
    await flush();

    expect(nav.status.value).toBe("ready");
    expect(router.currentRoute.value.query).toEqual(shown);
    expect(replace).toHaveBeenCalledWith({ path: "/logs/explore", query: shown });
    expect(store.sourceId).toBe(otherTeamSource.id);
    expect(query).toHaveBeenCalledTimes(before);
    router.back();
    await vi.waitFor(() => expect(router.currentRoute.value.query).toEqual(shown));
    expect(query).toHaveBeenCalledTimes(before);
  });

  it("opens another team's link after the current context changes during resolution", async () => {
    const { router, nav, query } = await mountExplorer();
    await settle();
    const listReady = deferred();
    const signals: AbortSignal[] = [];
    vi.mocked(sourcesApi.listTeamSources).mockImplementation(async (teamId, options) => {
      if (teamId === otherTeam.id) {
        if (options?.signal) signals.push(options.signal);
        await Promise.race([listReady.done, untilAborted(options?.signal)]);
      }
      return ok(sourcesOfTeam(teamId));
    });
    const before = query.mock.calls.length;
    await router.push({ path: "/logs/explore", query: { team: "2", source: "7", q: 'level="error"' } });
    await vi.waitFor(() => expect(signals).toHaveLength(1));
    useContextStore().selectSource(otherSource.id);
    await flush();
    expect(signals[0]?.aborted).toBe(false);
    listReady.release();
    await vi.waitFor(() => expect(nav.status.value).toBe("ready"));
    await settle();
    expect(useContextStore().teamId).toBe(otherTeam.id);
    expect(query).toHaveBeenCalledTimes(before + 1);
    expect(query.mock.lastCall?.slice(0, 2)).toEqual([otherTeam.id, otherTeamSource.id]);
  });

  it("retries a canceled source list without showing an error or running a fallback", async () => {
    const { nav, query } = await mountExplorer(evidenceA, () => {
      vi.mocked(sourcesApi.listTeamSources).mockRejectedValueOnce({ status: "error", error_type: "CanceledError", message: "Request canceled" });
    });
    await settle();
    expect(nav.status.value).toBe("ready");
    expect(nav.error.value).toBeNull();
    expect(query).toHaveBeenCalledTimes(1);
    expect(query.mock.lastCall?.slice(0, 2)).toEqual([team.id, source.id]);
  });

  it("bounds retries when every source list is canceled", async () => {
    const { nav, query } = await mountExplorer(evidenceA, () => {
      vi.mocked(sourcesApi.listTeamSources).mockRejectedValue({ status: "error", error_type: "CanceledError", message: "Request canceled" });
    });
    expect(nav.status.value).toBe("error");
    expect(nav.error.value).toBe(i18n.global.t("explore.sourcesChanged"));
    expect(sourcesApi.listTeamSources).toHaveBeenCalledTimes(3);
    expect(query).not.toHaveBeenCalled();
  });

  it.each(["teams", "share", "saved"])("localizes its %s error", async (entry) => {
    i18n.global.setLocaleMessage("navigator-test", {
      "explore.noTeams": "Localized teams error",
      "explore.shareNotFound": "Localized share error",
      "pages.savedQueryNotFound": "Localized saved error",
    });
    i18n.global.locale.value = "navigator-test";
    const location: Record<string, string> = entry === "share" ? { share: "tok" } : entry === "saved" ? { id: "42" } : {};
    const { nav, query } = await mountExplorer(location, () => {
      vi.mocked(teamsApi.listUserTeams).mockReturnValue(ok([]));
      vi.spyOn(exploreApi, "getQueryShare").mockReturnValue(ok(null) as never);
      vi.spyOn(savedQueriesApi, "resolve").mockReturnValue(ok(null) as never);
    });
    expect(nav.status.value).toBe("error");
    expect(nav.error.value).toBe(`Localized ${entry} error`);
    expect(query).not.toHaveBeenCalled();
  });

  it.each(["team", "source"])("re-picking the shown %s cancels a pending pick", async (pick) => {
    const { router, nav, query, store } = await mountExplorer(evidenceA);
    await settle();
    const ready = deferred();
    vi.mocked(sourcesApi.listTeamSources).mockImplementation(async teamId => {
      if (teamId === otherTeam.id) await ready.done;
      return ok(sourcesOfTeam(teamId));
    });
    vi.mocked(sourcesApi.getTeamSource).mockImplementation(async (_team, id) => {
      if (id === otherSource.id) await ready.done;
      return ok(sourceById(id));
    });
    const before = query.mock.calls.length;
    if (pick === "team") await nav.selectTeam(otherTeam.id);
    else await nav.selectSource(otherSource.id);
    await vi.waitFor(() => expect(nav.status.value).toBe("navigating"));
    expect(nav.pending.value).toMatchObject(pick === "team" ? { teamId: otherTeam.id, sourceId: null } : { teamId: team.id, sourceId: otherSource.id });
    if (pick === "team") await nav.selectTeam(team.id);
    else await nav.selectSource(source.id);
    await flush();
    expect(nav.status.value).toBe("ready");
    expect(router.currentRoute.value.query).toMatchObject(evidenceA);
    ready.release();
    await flush();
    await settle();
    expect(nav.pending.value).toBeNull();
    expect(useContextStore().teamId).toBe(team.id);
    expect(store.sourceId).toBe(source.id);
    expect(query).toHaveBeenCalledTimes(before);
  });

  it("opens a link to another source with the link's query and window", async () => {
    const { router, store, query } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));

    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceOther }));
    expect(store.sourceId).toBe(otherSource.id);
    expectOpen(router, store, query, evidenceOther);
  });

  it("goes Back to the previous source's query after picking another source", async () => {
    const { router, store, query, nav } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceB }));
    store.setLogchefqlCode('unrun="edit"');

    await expectOneRun(query, () => nav.selectSource(otherSource.id));
    expect(router.currentRoute.value.query.source).toBe(String(otherSource.id));

    await expectOneRun(query, async () => {
      router.back();
      await vi.waitFor(() => expect(router.currentRoute.value.query.source).toBe(String(source.id)));
    });
    expect(store.sourceId).toBe(source.id);
    expectOpen(router, store, query, evidenceB);
  });

  it("keeps the URL in step with a window chosen after picking a source", async () => {
    const { router, query, nav } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => nav.selectSource(otherSource.id));

    await expectOneRun(query, async () => nav.setWindow({ kind: "relative", spec: "15m" }));
    expect(router.currentRoute.value.query).toMatchObject({ source: String(otherSource.id), t: "15m" });
  });

  it("runs nothing when Back returns to the shown query before the next source loads", async () => {
    const { router, store, query } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));

    let releaseOther: () => void = () => {};
    const otherLoaded = new Promise<void>((resolve) => { releaseOther = resolve; });
    vi.mocked(sourcesApi.getTeamSource).mockImplementation(async (_teamId: number, sourceId: number) => {
      if (sourceId === otherSource.id) await otherLoaded;
      return ok(sourceById(sourceId)) as never;
    });

    await raceAndOutwait(query, async () => {
      await router.push({ path: "/logs/explore", query: evidenceOther });
      await vi.waitFor(() => expect(sourcesApi.getTeamSource).toHaveBeenCalledWith(team.id, otherSource.id, expect.anything()));
      router.back();
      await vi.waitFor(() => expect(router.currentRoute.value.query.source).toBe(String(source.id)));
      releaseOther();
    }, expectNoRun);
    expect(store.sourceId).toBe(source.id);
    expectOpen(router, store, query, evidenceA);
  });

  it("waits for the current team's sources when a left team's list returns first", async () => {
    const { router, query, store, nav } = await mountExplorer();
    await settle();
    const thirdTeam = { ...team, id: 9 };
    const currentSource = { ...source, id: 91 };
    useTeamsStore().userTeams.push(thirdTeam);
    const leftLoaded = deferred();
    const currentLoaded = deferred();
    vi.mocked(sourcesApi.listTeamSources).mockImplementation(async (teamId) => {
      if (teamId === otherTeam.id) await leftLoaded.done;
      if (teamId === thirdTeam.id) await currentLoaded.done;
      return ok(teamId === thirdTeam.id ? [{ ...source, id: 90 }, currentSource] : sourcesOfTeam(teamId));
    });
    vi.mocked(sourcesApi.getTeamSource).mockImplementation(async (_teamId, sourceId) =>
      ok(sourceId === currentSource.id ? currentSource : sourceById(sourceId)));
    const before = query.mock.calls.length;
    await nav.selectTeam(otherTeam.id);
    await vi.waitFor(() => expect(sourcesApi.listTeamSources).toHaveBeenCalledWith(otherTeam.id, expect.anything()));
    await router.push({ path: "/logs/explore", query: { team: String(thirdTeam.id), source: String(currentSource.id) } });
    await vi.waitFor(() => expect(sourcesApi.listTeamSources).toHaveBeenCalledWith(thirdTeam.id, expect.anything()));
    leftLoaded.release();
    await flush();
    expect(nav.status.value).toBe("navigating");
    expect(store.sourceId).toBe(source.id);
    expect(query).toHaveBeenCalledTimes(before);
    currentLoaded.release();
    await vi.waitFor(() => expect(nav.status.value).toBe("ready"));
    await settle();
    expect(useContextStore().teamId).toBe(thirdTeam.id);
    expect(store.sourceId).toBe(currentSource.id);
    expect(useSourcesStore().teamSources.map(source => source.id)).toEqual([90, 91]);
    expect(query).toHaveBeenCalledTimes(before + 1);
  });

  it("keeps a remembered source when Explorer opens a stale source link", async () => {
    const { store } = await mountExplorer({ team: "1", source: "99999" }, () => {
      localStorage.setItem("logchef_context", JSON.stringify({ lastTeamId: 1, sourcePerTeam: { 1: otherSource.id } }));
    });
    await settle();
    expect(store.sourceId).toBe(otherSource.id);
    expect(useContextStore().getStoredDefaults().sourceId).toBe(otherSource.id);
  });

  it("opens the last of two quick links when the first source is still loading", async () => {
    const { router, store, query } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));

    let releaseOther: () => void = () => {};
    const otherLoaded = new Promise<void>((resolve) => { releaseOther = resolve; });
    vi.mocked(sourcesApi.getTeamSource).mockImplementation(async (_teamId: number, sourceId: number) => {
      if (sourceId === otherSource.id) await otherLoaded;
      return ok(sourceById(sourceId)) as never;
    });

    await raceAndOutwait(query, async () => {
      await router.push({ path: "/logs/explore", query: evidenceOther });
      await vi.waitFor(() => expect(sourcesApi.getTeamSource).toHaveBeenCalledWith(team.id, otherSource.id, expect.anything()));
      await router.push({ path: "/logs/explore", query: evidenceB });
      releaseOther();
      await vi.waitFor(() => expect(store.sourceId).toBe(source.id));
    });
    expect(store.sourceId).toBe(source.id);
    expectOpen(router, store, query, evidenceB);
  });

  it("goes Back to the previous team's query after picking another team", async () => {
    const { router, store, query, nav } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));

    await expectOneRun(query, () => nav.selectTeam(otherTeam.id));
    expect(router.currentRoute.value.query).toMatchObject({ team: String(otherTeam.id), source: String(otherTeamSource.id) });

    await expectOneRun(query, async () => {
      router.back();
      await vi.waitFor(() => expect(router.currentRoute.value.query.team).toBe(String(team.id)));
    });
    expect(store.sourceId).toBe(source.id);
    expectOpen(router, store, query, evidenceA);
  });

  it("keeps Back and Forward working after re-picking the current source", async () => {
    const { router, store, query, nav } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceB }));

    await nav.selectSource(source.id);
    await settle();

    await expectOneRun(query, async () => {
      router.back();
      await vi.waitFor(() => expect(router.currentRoute.value.query.start).toBe(evidenceA.start));
    });
    await expectOneRun(query, async () => {
      router.forward();
      await vi.waitFor(() => expect(router.currentRoute.value.query.start).toBe(evidenceB.start));
    });
    expectOpen(router, store, query, evidenceB);
  });

  it("pushes the mode the picked source supports", async () => {
    const { router, store, query, nav } = await mountExplorer();
    await settle();
    vi.mocked(sourcesApi.getTeamSource).mockImplementation(async (_teamId: number, sourceId: number) => {
      await new Promise((resolve) => setTimeout(resolve, 80));
      return ok(sourceById(sourceId)) as never;
    });

    await nav.selectSource(sqlOnlySource.id);
    await vi.waitFor(() => expect(store.activeMode).toBe("native"));
    await settle();
    expect(query).toHaveBeenCalledTimes(1);
    expect(router.currentRoute.value.query).toMatchObject({ source: String(sqlOnlySource.id), mode: "native" });
  });

  it("re-runs when the user chooses the same relative range again", async () => {
    const { router, query, nav } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));

    await expectOneRun(query, async () => nav.setWindow({ kind: "relative", spec: "15m" }));
    await expectOneRun(query, async () => nav.setWindow({ kind: "relative", spec: "15m" }));
    expect(router.currentRoute.value.query).toMatchObject({ t: "15m", q: evidenceA.q });
  });
  it("runs one query on a fresh load whose source details arrive after the link is read", async () => {
    const { query } = await mountExplorer(evidenceA, () => {
      vi.mocked(sourcesApi.getTeamSource).mockImplementation(async (_teamId: number, sourceId: number) => {
        await new Promise((resolve) => setTimeout(resolve, 80));
        return ok(sourceById(sourceId)) as never;
      });
    });
    await settle();
    expect(query).toHaveBeenCalledTimes(1);
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: evidenceA.q });
  });

  it("runs one query for a saved query link on another source", async () => {
    const { router, query } = await mountExplorer({ team: "1", source: "3", id: "42" }, () => {
      vi.spyOn(savedQueriesApi, "resolve").mockReturnValue(ok({ ...savedOnOtherSource, query_content: savedContent('saved="yes"') }) as never);
    });
    await settle();
    expect(query).toHaveBeenCalledTimes(1);
    expect(query.mock.lastCall?.[1]).toBe(otherSource.id);
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'saved="yes"', limit: 50 });
    expect(router.currentRoute.value.query).toMatchObject({ source: String(otherSource.id), id: "42" });
  });

  it("opens a saved query picked on another source with one run", async () => {
    const { router, query, nav } = await mountExplorer();
    await settle();
    vi.spyOn(savedQueriesApi, "resolve").mockReturnValue(ok({ ...savedOnOtherSource, query_content: savedContent('picked="yes"') }) as never);

    await expectOneRun(query, () => nav.openSavedQuery({ id: 42, source_id: otherSource.id }));
    expect(query.mock.lastCall?.[1]).toBe(otherSource.id);
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'picked="yes"' });
    expect(router.currentRoute.value.query).toMatchObject({ source: String(otherSource.id), id: "42" });
  });

  it("runs one query for a share link on another source", async () => {
    const { router, query } = await mountExplorer({ team: "1", source: "3", share: "tok" }, () => {
      vi.spyOn(exploreApi, "getQueryShare").mockReturnValue(ok(shareOnOtherSource) as never);
    });
    await settle();
    expect(query).toHaveBeenCalledTimes(1);
    expect(query.mock.lastCall?.[1]).toBe(otherSource.id);
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'shared="yes"', limit: 50 });
    expect(router.currentRoute.value.query).toMatchObject({ source: String(otherSource.id), share: "tok" });
  });

  it("opens a share's layout over the remembered view, writes no view, and lets a URL view win", async () => {
    const layout = { version: 1, columns: [{ name: "host", width: 200 }] };
    setSavedViewList({ views: [savedView(12, "errors")], default_view_id: null });
    localStorage.setItem(`logchef-activeView-1-${otherSource.id}`, "12");
    const { router } = await mountExplorer({ share: "tok" }, () => {
      vi.spyOn(exploreApi, "getQueryShare").mockReturnValue(ok({ ...shareOnOtherSource, payload: { ...shareOnOtherSource.payload, layout } }) as never);
    });
    await settle();
    const views = useSavedViewsStore();
    expect(views.sharedLayout).toEqual(layout);
    expect(views.activeViewId).toBeNull();
    expect(router.currentRoute.value.query).toMatchObject({ share: "tok" });
    expect(router.currentRoute.value.query.view).toBeUndefined();
    expect(localStorage.getItem(`logchef-activeView-1-${otherSource.id}`)).toBe("12");

    await router.push({ path: "/logs/explore", query: { share: "tok", view: "12" } });
    await settle();
    expect(views.activeViewId).toBe(12);
    expect(views.sharedLayout).toBeNull();
  });

  it("shows the server's error for a share link it cannot open, and runs nothing", async () => {
    const { query, nav } = await mountExplorer({ share: "gone" }, () => {
      vi.spyOn(exploreApi, "getQueryShare").mockRejectedValue({ status: "error", message: "Share link expired", error_type: "NotFoundError" });
    });
    await settle();
    expect(nav.status.value).toBe("error");
    expect(nav.error.value).toBe("Share link expired");
    expect(query).not.toHaveBeenCalled();
  });

  it("opens the first connected source of a picked team", async () => {
    const { router, store, query, nav } = await mountExplorer();
    await settle();
    vi.mocked(sourcesApi.listTeamSources).mockImplementation(
      (teamId: number) => ok(teamId === otherTeam.id ? [offlineSource, otherTeamSource] : sourcesOfTeam(teamId)) as never,
    );

    const before = query.mock.calls.length;
    await nav.selectTeam(otherTeam.id);
    await settle();
    expect(store.sourceId).toBe(otherTeamSource.id);
    expect(query.mock.calls.length - before).toBe(1);
    expect(router.currentRoute.value.query).toMatchObject({ team: String(otherTeam.id), source: String(otherTeamSource.id) });
  });

  it("writes the restored draft of a bare team and source link to the URL", async () => {
    const { router, store } = await mountExplorer();
    await settle();
    expect(store.logchefqlCode).toBe('draft="yes"');
    expect(router.currentRoute.value.query).toMatchObject({ team: "1", source: "3", mode: "logchefql", q: 'draft="yes"', t: "7d", limit: "100" });
  });

  it("records the default SQL a SQL-only source runs, and reopening that URL runs it", async () => {
    const native = vi.spyOn(exploreApi, "getLogs").mockReturnValue(ok(noLogs));
    const { router } = await mountExplorer({ team: "1", source: String(sqlOnlySource.id) }, () => localStorage.clear());
    await settle();
    expect(native).toHaveBeenCalledTimes(1);
    const sent = native.mock.lastCall?.[1].query_text;
    expect(sent).toContain("FROM logs.checkout");
    expect(router.currentRoute.value.query).toMatchObject({ mode: "native", sql: sent });

    const recorded = Object.fromEntries(Object.entries(router.currentRoute.value.query).map(([key, value]) => [key, String(value)]));
    unmountExplorer();
    native.mockClear();
    const reopened = await mountExplorer(recorded);
    await settle();
    expect(native).toHaveBeenCalledTimes(1);
    expect(native.mock.lastCall?.[1].query_text).toBe(sent);

    reopened.store.setNativeQuery("");
    await reopened.nav.run();
    await settle();
    expect(native).toHaveBeenCalledTimes(2);
    expect(reopened.router.currentRoute.value.query.sql).toBe(native.mock.lastCall?.[1].query_text);
    expect(reopened.store.nativeQuery).toBe(native.mock.lastCall?.[1].query_text);
  });

  it("shows and records nothing for a Run that a link supersedes", async () => {
    const { router, store, query, nav, rows } = await mountExplorer();
    await settle();
    const response = deferred();
    query.mockImplementationOnce(async () => {
      await response.done;
      return ok({ ...noLogs, logs: [{ msg: "superseded" }] }) as never;
    });
    store.setLogchefqlCode('typed="yes"');
    nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'typed="yes"' }));

    await expectOneRun(query, async () => {
      await router.push({ path: "/logs/explore", query: evidenceA });
      await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: evidenceA.q }));
      response.release();
    });
    expectOpen(router, store, query, evidenceA);
    expect(rows()).toEqual([]);
  });

  it("releases a Run immediately on Stop and ignores its late error", async () => {
    const { store, query, nav, isRunning, banner } = await mountExplorer();
    await settle();
    const response = deferred();
    query.mockImplementationOnce(async () => {
      await response.done;
      throw { status: "error", message: "Late error", error_type: "ValidationError" };
    });
    store.setLogchefqlCode("stopped=");
    nav.run();
    await vi.waitFor(() => expect(isRunning()).toBe(true));
    nav.cancel();
    expect(isRunning()).toBe(false);
    response.release();
    await flush();
    expect(banner()).toBeNull();
  });

  it("opens a picked source when Stop cancels the query that ran before the pick", async () => {
    const { router, store, query, nav } = await mountExplorer(evidenceA);
    await settle();
    const response = deferred();
    query.mockImplementationOnce(async () => {
      await response.done;
      return ok(noLogs) as never;
    });
    const details = deferred();
    vi.mocked(sourcesApi.getTeamSource).mockImplementation(async (_teamId: number, sourceId: number) => {
      if (sourceId === otherSource.id) await details.done;
      return ok(sourceById(sourceId)) as never;
    });
    store.setLogchefqlCode('slow="yes"');
    nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'slow="yes"' }));

    await router.push({ path: "/logs/explore", query: { team: "1", source: String(otherSource.id) } });
    expect(nav.status.value).toBe("navigating");
    nav.cancel();
    details.release();
    response.release();

    await vi.waitFor(() => expect(nav.status.value).toBe("ready"));
    await settle();
    expect(store.sourceId).toBe(otherSource.id);
    expect(query.mock.lastCall?.[1]).toBe(otherSource.id);
    expect(router.currentRoute.value.query).toMatchObject({ source: String(otherSource.id), mode: "logchefql" });
  });

  it("keeps a superseded Run's late error from ending a newer Run", async () => {
    const { router, store, query, nav, isRunning, banner } = await mountExplorer();
    await settle();
    const old = deferred();
    const newer = deferred();
    query
      .mockImplementationOnce(async () => { await old.done; throw { status: "error", message: "Old error", error_type: "ValidationError" }; })
      .mockImplementationOnce(async () => { await newer.done; return ok(noLogs) as never; });
    store.setLogchefqlCode("old=");
    nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: "old=" }));
    await router.push({ path: "/logs/explore", query: { team: "1", source: "3", mode: "native", sql: "" } });
    await vi.waitFor(() => expect(store.activeMode).toBe("native"));
    expect(isRunning()).toBe(false);
    store.setActiveMode("logchefql");
    store.setLogchefqlCode('newer="yes"');
    nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'newer="yes"' }));
    old.release();
    await flush();
    expect(isRunning()).toBe(true);
    expect(banner()).toBeNull();
    newer.release();
    await settle();
  });

  it("pushes one history entry with the query a Run ran, not the edits typed while it ran", async () => {
    const { router, store, query, nav } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));
    const response = deferred();
    query.mockImplementationOnce(async () => {
      await response.done;
      return ok(noLogs) as never;
    });
    store.setLogchefqlCode('ran="yes"');

    const calls = query.mock.calls.length;
    await expectOneRun(query, async () => {
      const running = nav.run();
      await vi.waitFor(() => expect(query).toHaveBeenCalledTimes(calls + 1));
      store.setLogchefqlCode('typed="later"');
      response.release();
      await running;
    });
    expect(router.currentRoute.value.query.q).toBe('ran="yes"');
    expect(store.logchefqlCode).toBe('typed="later"');

    await expectOneRun(query, async () => {
      router.back();
      await vi.waitFor(() => expect(router.currentRoute.value.query.q).toBe(evidenceA.q));
    });
  });

  it("sends one request, keeps the rows and records nothing for a Run whose LogchefQL is invalid", async () => {
    const { router, store, query, nav, rows, banner } = await openWithRows();
    await settle();
    query.mockRejectedValueOnce({ status: "error", message: "Expected a field value", error_type: "ValidationError" });
    store.setLogchefqlCode("level=");

    await expectOneRun(query, async () => nav.run());
    expect(logchefqlApi.validate).not.toHaveBeenCalled();
    expect(banner()).toBe("Expected a field value");
    expect(rows()).toEqual([{ msg: "A" }]);
    expect(router.currentRoute.value.query.q).toBe(evidenceA.q);
  });

  it("runs once and replaces the URL when the limit changes", async () => {
    const { router, query, nav } = await mountExplorer();
    await settle();
    await expectOneRun(query, () => router.push({ path: "/logs/explore", query: evidenceA }));

    await expectOneRun(query, async () => nav.setLimit(500));
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: evidenceA.q, limit: 500 });
    expect(router.currentRoute.value.query).toMatchObject({ q: evidenceA.q, limit: "500" });

    router.back();
    await vi.waitFor(() => expect(router.currentRoute.value.query.q).toBe('draft="yes"'));
  });

  it.each([
    ["window", (nav: ReturnType<typeof useExplorerNavigator>) => nav.setWindow({ kind: "relative", spec: "1h" })],
    ["zoom", (nav: ReturnType<typeof useExplorerNavigator>) => nav.setWindow({ kind: "absolute", start: epochMs(1792346400000), end: epochMs(1792350000000) })],
    ["limit", (nav: ReturnType<typeof useExplorerNavigator>) => nav.setLimit(500)],
  ])("replays the last-run text on a %s change and preserves an invalid draft", async (_change, change) => {
    const { router, store, query, nav } = await mountExplorer(evidenceA);
    await settle();
    store.setLogchefqlCode('level="error" and');
    await expectOneRun(query, async () => change(nav));
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: evidenceA.q });
    expect(router.currentRoute.value.query.q).toBe(evidenceA.q);
    expect(store.logchefqlCode).toBe('level="error" and');
    expect(JSON.parse(localStorage.getItem('logchef.explore.draft.1.3') ?? '{}').logchefqlCode).toBe('level="error" and');
    expect(logchefqlApi.validate).not.toHaveBeenCalled();
  });

  it.each(["stopped", "failed"])("keeps the last successful query after a %s Run", async (outcome) => {
    const { router, store, query, nav, rows } = await openWithRows();
    await settle();
    const response = deferred();
    query.mockImplementationOnce(async (_team, _source, _request, options) => {
      await response.done;
      if (options?.signal?.aborted) throw new DOMException("Request canceled", "AbortError");
      throw new Error("Query failed");
    });
    store.setLogchefqlCode('service="cart"');
    nav.run();
    await vi.waitFor(() => expect(query.mock.lastCall?.[2]).toMatchObject({ query: 'service="cart"' }));
    if (outcome === "stopped") nav.cancel();
    response.release();
    await settle();

    expect(rows()).toEqual([{ msg: "A" }]);
    expect(router.currentRoute.value.query.q).toBe(evidenceA.q);
    await expectOneRun(query, async () => nav.setWindow({ kind: "relative", spec: "1h" }));
    expect(query.mock.lastCall?.[2]).toMatchObject({ query: evidenceA.q });
    expect(router.currentRoute.value.query.q).toBe(evidenceA.q);
    expect(store.logchefqlCode).toBe('service="cart"');
  });
});
