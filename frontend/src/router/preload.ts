import type { RouteComponent, Router } from "vue-router";

/**
 * Starts downloading the code of the page in the address bar, so it arrives
 * while the session check runs. The navigation still decides what is shown.
 */
export function preloadInitialRoute(router: Router): void {
  // Signed-out visitors go to the login page and do not need the code.
  if (!localStorage.getItem("hadPreviousSession")) return;

  let route = router.resolve(router.options.history.location);
  // resolve() does not follow redirects, and "/" is one.
  for (let redirect = route.matched.at(-1)?.redirect; redirect; redirect = route.matched.at(-1)?.redirect) {
    if (typeof redirect === "function") return;
    route = router.resolve(redirect);
  }

  for (const { components } of route.matched) {
    const component = components?.default;
    if (typeof component !== "function") continue;
    // The navigation calls the same loader again and handles a failure itself.
    (component as () => Promise<RouteComponent>)().catch(() => undefined);
  }
}
