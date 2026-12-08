// @vitest-environment node
import { readdirSync, readFileSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { describe, expect, it } from "vitest";

// Every list in the app searches, sorts, confirms and shows its empty state
// the same way. `components/layout/index.ts` names the shared pieces. These
// rules catch a new view that builds its own.

const src = resolve(import.meta.dirname, "..");

function sources(dir: string, out: string[] = []): string[] {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) {
      if (entry.name !== "__tests__") sources(path, out);
    } else if (/\.(vue|ts)$/.test(entry.name) && !/\.test\.ts$/.test(entry.name)) {
      out.push(path);
    }
  }
  return out;
}

const files = sources(src).map((path) => ({ name: relative(src, path), text: readFileSync(path, "utf8") }));

// Tables that show a result or a detail, not a list of named items.
const TABLES_WITHOUT_LIST_BEHAVIOR = new Set([
  "views/admin/AdminSettings.vue",
  "views/admin/QueryActivity.vue",
  "views/alerts/AlertDetail.vue",
  "views/dashboards/components/PanelTable.vue",
  "views/sources/components/SourceInspectionSchema.vue",
]);

// A dialog with more than a confirm and a cancel action.
const OWN_ALERT_DIALOGS = new Set(["views/dashboards/components/DashboardConflictDialog.vue"]);

describe("list views", () => {
  it("search and sort a table through useTableSearchSort", () => {
    const own = files
      .filter((f) => f.name.startsWith("views/") && f.name.endsWith(".vue"))
      .filter((f) => /<Table[\s>]/.test(f.text) && !f.text.includes("useTableSearchSort"))
      .map((f) => f.name)
      .filter((name) => !TABLES_WITHOUT_LIST_BEHAVIOR.has(name));
    expect(own, "use SearchInput, SortHeader and useTableSearchSort as views/access/teams/TeamsList.vue does").toEqual([]);
  });

  it("give every persisted sort its own persistKey", () => {
    const keys = files.flatMap((f) => [...f.text.matchAll(/^\s*persistKey:\s*["']([^"']+)["']/gm)].map((m) => m[1]));
    const repeated = keys.filter((key, index) => keys.indexOf(key) !== index);
    expect(keys.length).toBeGreaterThan(0);
    expect(repeated, "two lists with one persistKey overwrite each other's saved sort").toEqual([]);
  });

  it("confirm a destructive action with ConfirmDialog", () => {
    const own = files
      .filter((f) => f.name.endsWith(".vue") && !f.name.startsWith("components/ui/"))
      .filter((f) => /<AlertDialog[\s>]/.test(f.text))
      .map((f) => f.name)
      .filter((name) => !OWN_ALERT_DIALOGS.has(name));
    expect(own, "use components/ui/ConfirmDialog.vue").toEqual([]);
  });
});
