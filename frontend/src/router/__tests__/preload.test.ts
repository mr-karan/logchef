import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { defineComponent } from "vue";
import { createMemoryHistory, createRouter } from "vue-router";
import { preloadInitialRoute } from "../preload";

const Page = defineComponent({ render: () => null });

function setup(path: string) {
  const layout = vi.fn(async () => Page);
  const explore = vi.fn(async () => Page);
  const library = vi.fn(async () => Page);
  const history = createMemoryHistory("/logchef/");
  history.replace(path);
  const router = createRouter({
    history,
    routes: [
      { path: "/", redirect: "/logs/explore" },
      {
        path: "/logs",
        component: layout,
        children: [
          { path: "explore", component: explore },
          { path: "library", component: library },
        ],
      },
    ],
  });
  return { router, layout, explore, library };
}

beforeEach(() => localStorage.setItem("hadPreviousSession", "true"));
afterEach(() => localStorage.clear());

it("loads the layout and page of the opened URL without navigating", () => {
  const { router, layout, explore, library } = setup("/logs/library?team=1");

  preloadInitialRoute(router);

  expect(layout).toHaveBeenCalledOnce();
  expect(library).toHaveBeenCalledOnce();
  expect(explore).not.toHaveBeenCalled();
  expect(router.currentRoute.value.matched).toEqual([]);
});

it("follows the redirect from the root URL", () => {
  const { router, explore } = setup("/");

  preloadInitialRoute(router);

  expect(explore).toHaveBeenCalledOnce();
});

it("loads nothing for a visitor without an earlier session", () => {
  localStorage.clear();
  const { router, layout, library } = setup("/logs/library");

  preloadInitialRoute(router);

  expect(layout).not.toHaveBeenCalled();
  expect(library).not.toHaveBeenCalled();
});

it("leaves the navigation working when the early download fails", async () => {
  const { router, library } = setup("/logs/library");
  library.mockRejectedValueOnce(new Error("Failed to fetch dynamically imported module"));

  preloadInitialRoute(router);
  await router.push("/logs/library");

  expect(router.currentRoute.value.path).toBe("/logs/library");
  expect(router.currentRoute.value.matched[1]?.components?.default).toBe(Page);
});
