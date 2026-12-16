import { createPinia } from "pinia";
import { afterEach, expect, it, vi } from "vitest";
import { createApp, nextTick, type App } from "vue";
import { exploreApi, type QueryHistoryRecord } from "@/api/explore";
import { i18n } from "@/i18n";
import QueryHistoryPanel from "../QueryHistoryPanel.vue";

const push = vi.hoisted(() => vi.fn().mockResolvedValue(undefined));
vi.mock("vue-router", async (importOriginal) => ({
  ...await importOriginal<typeof import("vue-router")>(),
  useRouter: () => ({ push }),
}));
vi.mock("@/stores/sources", () => ({
  useSourcesStore: () => ({
    getSourceById: (id: number) => id === 3 ? { name: "Production Logs" } : undefined,
    getTeamSourceById: () => undefined,
  }),
}));

const longQuery = "  SELECT\n    timestamp,\n    status\n  FROM requests\n  WHERE status >= 500";
const entries: QueryHistoryRecord[] = [
  {
    id: 2,
    team_id: 1,
    source_id: 3,
    query_text: longQuery,
    query_language: "clickhouse-sql",
    duration_ms: 50,
    row_count: 2,
    created_at: "2026-11-12T12:01:00Z",
  },
  {
    id: 1,
    team_id: 1,
    source_id: 4,
    query_text: "status = 404",
    query_language: "logchefql",
    duration_ms: 20,
    row_count: 3,
    created_at: "2026-11-12T12:00:00Z",
  },
];

let app: App | undefined;

afterEach(() => {
  app?.unmount();
  document.body.innerHTML = "";
  vi.restoreAllMocks();
  push.mockClear();
});

function find<T extends HTMLElement>(selector: string): T {
  const element = document.querySelector<T>(selector);
  if (!element) throw new Error(`Missing element: ${selector}`);
  return element;
}

async function openPanel(history = entries) {
  const load = vi.spyOn(exploreApi, "getMyQueryHistory").mockResolvedValue({
    status: "success",
    data: history,
  });
  const host = document.createElement("div");
  document.body.appendChild(host);
  app = createApp(QueryHistoryPanel);
  app.use(createPinia()).use(i18n).mount(host);
  find<HTMLButtonElement>('button[aria-haspopup="dialog"]').click();
  await vi.waitFor(() => {
    expect(load).toHaveBeenCalledWith(200);
    if (history.length) expect(document.querySelectorAll("article")).toHaveLength(history.length);
    else expect(document.body.textContent).toContain("No query history yet");
  });
}

function visibleQueries() {
  return [...document.querySelectorAll("article pre")].map((query) => query.textContent);
}

async function searchFor(value: string) {
  const input = find<HTMLInputElement>('input[aria-label="Search query history"]');
  input.value = value;
  input.dispatchEvent(new Event("input", { bubbles: true }));
  await nextTick();
}

it.each([
  [" status ", [longQuery, "status = 404"]],
  ["wHeRe StAtUs >= 500", [longQuery]],
  ["pRoDuCtIoN LoGs", [longQuery]],
  ["LOGCHEFQL", ["status = 404"]],
  ["from requests where status", [longQuery]],
])("filters history for %j in newest-first order", async (term, matches) => {
  await openPanel();
  await searchFor(term);
  expect(visibleQueries()).toEqual(matches);
});

it("shows a no-match state and restores the list when the search is cleared", async () => {
  await openPanel();
  await searchFor("unmatched");
  expect(visibleQueries()).toEqual([]);
  expect(find('[data-slot="empty-state"]').textContent).toContain("No matching queries");

  const clear = find<HTMLButtonElement>('[data-slot="empty-state"] button');
  expect(clear.textContent).toContain("Clear search");
  clear.click();
  await nextTick();

  expect(find<HTMLInputElement>('input[type="search"]').value).toBe("");
  expect(visibleQueries()).toEqual([longQuery, "status = 404"]);
});

it("keeps the empty history message when there are no entries", async () => {
  await openPanel([]);
  expect(find('[data-slot="empty-state"]').textContent).toContain("No query history yet");
});

it("expands and collapses a query with its original whitespace without running it", async () => {
  await openPanel();
  const toggle = find<HTMLButtonElement>("article button[aria-controls]");
  const query = document.getElementById(toggle.getAttribute("aria-controls")!);
  expect(toggle.getAttribute("aria-expanded")).toBe("false");
  expect(query?.classList.contains("line-clamp-2")).toBe(true);

  toggle.click();
  await nextTick();

  expect(toggle.getAttribute("aria-expanded")).toBe("true");
  expect(query?.classList.contains("line-clamp-2")).toBe(false);
  expect(query?.classList.contains("whitespace-pre-wrap")).toBe(true);
  expect(query?.classList.contains("overflow-y-auto")).toBe(true);
  expect(query?.textContent).toBe(longQuery);

  toggle.click();
  await nextTick();
  expect(toggle.getAttribute("aria-expanded")).toBe("false");
  expect(push).not.toHaveBeenCalled();
});

it("runs the chosen history entry through the explorer", async () => {
  await openPanel();
  find<HTMLButtonElement>('article button[aria-label="Run query again"]').click();

  expect(push).toHaveBeenCalledExactlyOnceWith({
    path: "/logs/explore",
    query: { team: "1", source: "3", mode: "native", sql: longQuery },
  });
});

function footer() {
  return find('[role="dialog"] div.border-t').textContent?.trim();
}

it("counts matches against the whole history while searching", async () => {
  await openPanel();
  expect(footer()).toBe("2 recent queries");
  await searchFor("404");
  expect(footer()).toBe("1 of 2");
});

it("offers the full-query toggle only on queries the preview cuts off", async () => {
  await openPanel([
    ...entries,
    { ...entries[1]!, id: 0, query_text: "", created_at: "2026-11-12T11:59:00Z" },
  ]);
  const toggles = document.querySelectorAll("article button[aria-controls]");
  expect(toggles).toHaveLength(1);
  expect(visibleQueries()).toContain("(default query)");

  await searchFor("default query");
  expect(visibleQueries()).toEqual(["(default query)"]);
});

it("offers the full-query toggle on a long single-line query", async () => {
  const oneLine = "SELECT timestamp, host, status FROM http WHERE status >= 500 AND host = 'api'";
  await openPanel([{ ...entries[1]!, query_text: oneLine }]);
  expect(document.querySelectorAll("article button[aria-controls]")).toHaveLength(1);
});

it("opens an entry whose match is past the collapsed preview", async () => {
  const tail = "SELECT timestamp, host, method, request, status FROM http WHERE status >= 500\n  AND host != 'healthcheck.example'";
  await openPanel([{ ...entries[0]!, query_text: tail }]);
  const query = find("article pre");
  expect(query.classList.contains("line-clamp-2")).toBe(true);

  await searchFor("healthcheck");
  await nextTick();
  expect(query.classList.contains("line-clamp-2")).toBe(false);

  await searchFor("timestamp");
  await nextTick();
  expect(query.classList.contains("line-clamp-2")).toBe(true);
});

it("focuses the search box after loading and after clearing a search", async () => {
  await openPanel();
  const input = find<HTMLInputElement>('input[type="search"]');
  await vi.waitFor(() => expect(document.activeElement).toBe(input));

  await searchFor("unmatched");
  const clear = find<HTMLButtonElement>('[data-slot="empty-state"] button');
  clear.focus();
  expect(document.activeElement).toBe(clear);
  clear.click();
  await nextTick();
  await nextTick();
  expect(document.activeElement).toBe(find('input[type="search"]'));
});

async function reopen() {
  document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  await vi.waitFor(() => expect(document.querySelector("article")).toBeNull());
  find<HTMLButtonElement>('button[aria-haspopup="dialog"]').click();
  await vi.waitFor(() => expect(document.querySelectorAll("article")).toHaveLength(2));
}

it("starts each opening with an empty search and collapsed entries", async () => {
  await openPanel();
  find<HTMLButtonElement>("article button[aria-controls]").click();
  await nextTick();
  await reopen();
  expect(find("article button[aria-controls]").getAttribute("aria-expanded")).toBe("false");

  await searchFor("requests");
  await reopen();
  expect(find<HTMLInputElement>('input[type="search"]').value).toBe("");
});
