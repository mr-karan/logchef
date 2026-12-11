import { afterEach, describe, expect, it, vi } from "vitest";
import { createApp, h, nextTick, type App } from "vue";
import { createMemoryHistory, createRouter, RouterView } from "vue-router";
import { i18n } from "@/i18n";
import type { OAuthConsentRequest } from "@/api/oauth";
import type { TokenScope } from "@/lib/tokenScopes";

const getRequestMock = vi.fn();
const decideMock = vi.fn();

vi.mock("@/api/oauth", () => ({
  oauthApi: {
    getRequest: (...args: unknown[]) => getRequestMock(...args),
    decide: (...args: unknown[]) => decideMock(...args),
  },
}));

const { default: OAuthConsent } = await import("../OAuthConsent.vue");

function consentRequest(overrides: Partial<OAuthConsentRequest> = {}): OAuthConsentRequest {
  return {
    id: "req-1",
    client: {
      id: "logchef-cli",
      name: "Logchef CLI",
      kind: "native",
      classification: "builtin_cli",
    },
    instance: "http://127.0.0.1:8125",
    resource: "http://127.0.0.1:8125/api",
    resource_kind: "api",
    scopes: [
      { scope: "profile:read", description: "See your name and email address" },
      { scope: "alerts:read", description: "Read alerts and alert history" },
    ],
    write_scopes: [
      { scope: "alerts:write", description: "Create and edit inside-only alert rules" },
    ],
    write_grant_ttl_seconds: 86400,
    offline_access: true,
    redirect_uri: "http://127.0.0.1:54321/callback",
    redirect_origin: "http://127.0.0.1:54321",
    user: { id: 1, email: "alice@example.com", full_name: "Alice" },
    expires_at: "2026-12-12T10:00:00Z",
    ...overrides,
  };
}

let app: App | null = null;
let host: HTMLDivElement | null = null;

async function flush() {
  for (let i = 0; i < 6; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    await nextTick();
  }
}

async function mountConsent(req: OAuthConsentRequest) {
  getRequestMock.mockResolvedValue({ status: "success", data: req });
  decideMock.mockResolvedValue({ status: "success", data: { redirect_url: "http://127.0.0.1:54321/callback?code=abc" } });

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: "/oauth/consent", component: OAuthConsent }],
  });
  await router.push("/oauth/consent?request=req-1");

  host = document.createElement("div");
  document.body.appendChild(host);
  app = createApp({ render: () => h(RouterView) });
  app.use(i18n).use(router);
  app.mount(host);
  await flush();
  return host;
}

afterEach(() => {
  app?.unmount();
  app = null;
  host?.remove();
  host = null;
  getRequestMock.mockReset();
  decideMock.mockReset();
});

describe("OAuthConsent", () => {
  it("shows client identity header and defaults all write checkboxes to unchecked", async () => {
    const root = await mountConsent(consentRequest());

    expect(root.querySelector('[data-testid="oauth-client-trust-badge"]')?.textContent?.trim()).toBe("Built-in CLI");
    expect(root.querySelector('[data-testid="oauth-client-identity"]')?.textContent).toContain("logchef-cli");
    expect(root.querySelector('[data-testid="oauth-redirect-origin"]')?.textContent?.trim()).toBe("http://127.0.0.1:54321");
    expect(root.querySelector('[data-testid="oauth-resource"]')?.textContent).toContain("/api");

    const writeSection = root.querySelector('[data-testid="oauth-write-scopes"]');
    expect(writeSection?.textContent).toContain("Write access (temporary, expires in 24 hours)");

    const checkbox = root.querySelector<HTMLInputElement>('[data-testid="oauth-write-scope-alerts:write"]');
    expect(checkbox).not.toBeNull();
    expect(checkbox!.checked).toBe(false);

    // Approving without ticking sends an empty approved_write_scopes list (read-only grant).
    const approveBtn = root.querySelector<HTMLButtonElement>('[data-testid="oauth-approve"]');
    approveBtn!.click();
    await flush();

    expect(decideMock).toHaveBeenCalledWith("req-1", true, []);
  });

  it("submits checked write scopes when the user opts in", async () => {
    const root = await mountConsent(consentRequest());

    const checkbox = root.querySelector<HTMLInputElement>('[data-testid="oauth-write-scope-alerts:write"]')!;
    checkbox.checked = true;
    checkbox.dispatchEvent(new Event("change"));
    await nextTick();

    root.querySelector<HTMLButtonElement>('[data-testid="oauth-approve"]')!.click();
    await flush();

    expect(decideMock).toHaveBeenCalledWith("req-1", true, ["alerts:write" as TokenScope]);
  });

  it("labels dynamically registered clients as unverified", async () => {
    const root = await mountConsent(
      consentRequest({
        client: {
          id: "dcr-acme",
          name: "Acme Agent",
          kind: "dynamic",
          classification: "dynamic",
        },
        resource: "http://127.0.0.1:8125/mcp",
        resource_kind: "mcp",
        redirect_uri: "https://acme.example/cb",
        redirect_origin: "https://acme.example",
        write_scopes: [],
      }),
    );

    expect(root.querySelector('[data-testid="oauth-client-trust-badge"]')?.textContent?.trim()).toBe(
      "Dynamically registered — unverified",
    );
    expect(root.querySelector('[data-testid="oauth-resource"]')?.textContent).toContain("/mcp");
    expect(root.querySelector('[data-testid="oauth-write-scopes"]')).toBeNull();
  });
});
