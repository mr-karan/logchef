import { readFileSync, readdirSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { createI18n } from "vue-i18n";
import { locales } from "./locales";
import type { SourceFieldGroupId } from "@/lib/sourceFields";
import { TOKEN_SCOPE_OPTIONS, TOKEN_SCOPE_PRESETS } from "@/lib/tokenScopes";
import router from "@/router";
import { routePages } from "@/components/command-palette/pages";
import { alertStateLabels, severityLabels } from "./alertLabels";

function catalog(code: string): Record<string, string> {
  const data: unknown = JSON.parse(readFileSync(resolve("src/i18n/locales", `${code}.json`), "utf8"));
  if (typeof data !== "object" || data === null || Array.isArray(data)) throw new Error(`Invalid catalog: ${code}`);
  const messages: Record<string, string> = {};
  for (const [key, value] of Object.entries(data)) {
    if (typeof value !== "string" || !value.trim()) throw new Error(`Empty or invalid message: ${code}:${key}`);
    messages[key] = value;
  }
  return messages;
}

function placeholders(message: string): string[] {
  return [...new Set([...message.matchAll(/\{(\w+)\}/g)].map(match => match[1]))].sort();
}

const english = catalog("en");
const paletteTitleKeys = new Set(routePages(router).map(page => page.titleKey));

describe("translation catalogs", () => {
  it.each(locales)("translates opted-in palette route titles in $code", ({ code }) => {
    const messages = catalog(code);
    expect(paletteTitleKeys.size).toBeGreaterThan(0);
    for (const key of paletteTitleKeys) expect(messages[key], `${code}:${key}`).toBeDefined();
  });
  it("covers dynamically selected field groups and alert labels", () => {
    const groups: Record<SourceFieldGroupId, boolean> = { core: true, context: true, filterable: true, system: true, other: true };
    const keys = [
      ...Object.keys(groups).flatMap(group => [`fields.${group}.label`, `fields.${group}.description`]),
      ...Object.values(alertStateLabels),
      ...Object.values(severityLabels),
      ...TOKEN_SCOPE_OPTIONS.flatMap(option => [option.labelKey, option.descriptionKey, option.groupKey]),
      ...TOKEN_SCOPE_PRESETS.flatMap(preset => [preset.labelKey, preset.descriptionKey]),
      "access.tokenExpiry7Days",
      "access.tokenExpiry30Days",
      "access.tokenExpiry90Days",
      "access.tokenNeverExpires",
      "tokens.noAccess",
      "tokens.scopeCount",
    ];
    for (const key of keys) expect(Object.hasOwn(english, key), key).toBe(true);
  });
  it.each(locales.filter(locale => locale.code !== "en"))("translates Explorer link errors in $code", ({ code }) => {
    const messages = catalog(code);
    for (const key of ["explore.linkOpenFailed", "explore.sourcesChanged", "explore.shareNotFound", "explore.teamAccessDenied", "explore.sourceAccessDenied", "explore.sourceUnavailableFallback", "explore.teamNotFound", "pages.savedQueryNotFound", "pages.time"]) {
      expect(messages[key], `${code}:${key}`).toBeDefined();
      expect(messages[key], `${code}:${key}`).not.toBe(english[key]);
    }
  });

  it.each(locales)("describes an empty team without a selector placeholder in $code", ({ code }) => {
    const messages = catalog(code);
    expect(placeholders(messages["explore.noTeamSources"])).toEqual([]);
  });

  it("registers every catalog exactly once", () => {
    const files = readdirSync(resolve("src/i18n/locales")).map(name => name.replace(/\.json$/, "")).sort();
    expect(locales.map(locale => locale.code).sort()).toEqual(files);
  });

  it.each(locales)("validates every $code message and interpolation", ({ code }) => {
    const messages = catalog(code);
    const expectedKeys = Object.keys(english).filter(key => code === "en" || code === "zh-CN" || paletteTitleKeys.has(key) || key === "pages.savedQueryNotFound" || key === "pages.time" || (!key.startsWith("sources.") && !key.startsWith("pages.") && !key.startsWith("routes.") && !key.startsWith("tokens.") && !key.startsWith("access.") && !key.startsWith("admin.") && !key.startsWith("library.")));
    expect(Object.keys(messages).sort()).toEqual(expectedKeys.sort());
    const translator = createI18n({ legacy: false, locale: code, fallbackLocale: false, flatJson: true, messages: { [code]: { ...messages } } });
    try {
      for (const [key, message] of Object.entries(messages)) {
        expect(placeholders(message), `${code}:${key}`).toEqual(placeholders(english[key]));
        expect(message, `${code}:${key} must not contain HTML`).not.toMatch(/<\/?[a-z][^>]*>/i);
        const values: Record<string, string | number> = Object.fromEntries(placeholders(message).map(name => [name, name === "count" ? 2 : "sample"]));
        for (const count of [0, 1, 2]) {
          const rendered = translator.global.t(key, { ...values, count }, count);
          expect(rendered, `${code}:${key}`).not.toBe(key);
          expect(rendered, `${code}:${key}`).not.toMatch(/\{\w+\}/);
        }
      }
    } finally { translator.dispose(); }
  });

  it("never renders a translation with v-html", () => {
    const root = resolve("src");
    for (const name of readdirSync(root, { recursive: true, encoding: "utf8" })) {
      if (!name.endsWith(".vue")) continue;
      const source = readFileSync(`${root}/${name}`, "utf8");
      expect(source, `${name}: use i18n-t with named slots for a message that holds a link or code`).not.toMatch(/v-html="[^"]*\$?\bt\(/);
    }
  });

  it("resolves all literal translation keys used by the frontend", () => {
    const root = resolve("src");
    for (const name of readdirSync(root, { recursive: true, encoding: "utf8" })) {
      if (!/\.(vue|ts)$/.test(name) || name.endsWith(".test.ts")) continue;
      const source = readFileSync(`${root}/${name}`, "utf8");
      const references = [...source.matchAll(/\bt\(\s*["']([^"']+)["']|keypath=["']([^"']+)["']/g)];
      for (const match of references) expect(Object.hasOwn(english, match[1] ?? match[2]), `${name}: ${match[1] ?? match[2]}`).toBe(true);
    }

    const routes = readFileSync(resolve("src/router/index.ts"), "utf8");
    for (const match of routes.matchAll(/title:\s*"(routes\.[^"]+)"/g)) {
      expect(Object.hasOwn(english, match[1]), `route title: ${match[1]}`).toBe(true);
    }
  });
});
