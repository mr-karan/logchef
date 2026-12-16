<template>
  <Sheet v-model:open="isOpen">
    <SheetTrigger asChild>
      <Button variant="outline" size="sm" class="h-7 gap-1.5">
        <History class="w-3.5 h-3.5" />
        <span class='text-xs font-medium hidden sm:inline'>{{ t('ui.history') }}</span>
      </Button>
    </SheetTrigger>
    <SheetContent side="right" class="w-[480px] max-w-[92vw] sm:max-w-[480px] flex flex-col p-0" :aria-describedby="undefined">
      <SheetHeader class="p-4 pb-3 border-b">
        <SheetTitle class='text-sm font-medium'>{{ t('ui.queryHistory') }}</SheetTitle>
      </SheetHeader>

      <SearchInput
        ref="searchInput"
        v-if="!isLoading && !error && entries.length > 0"
        v-model="search"
        :placeholder="t('ui.searchQueryHistory')"
        class="mx-3 w-auto max-w-none"
      />

      <!-- Loading -->
      <LoadingState v-if="isLoading" :label="t('ui.loadingHistory2')" />

      <!-- Error -->
      <div v-else-if="error" class="flex flex-col items-center justify-center p-10 text-center">
        <p class="text-sm text-muted-foreground mb-3">{{ error }}</p>
        <Button variant='outline' size="sm" @click="loadHistory">{{ t('ui.retry') }}</Button>
      </div>

      <!-- Empty -->
      <EmptyState
        v-else-if="entries.length === 0"
        :icon="History"
        :title="t('ui.noQueryHistoryYet')"
        :description="t('ui.executeQueriesToSeeThemAppearHere')"
      />

      <EmptyState
        v-else-if="filteredEntries.length === 0"
        :icon="Search"
        :title="t('ui.noMatchingHistoryQueries')"
      >
        <template #action>
          <Button type="button" variant="outline" size="sm" @click="clearSearch">
            {{ t('ui.clearHistorySearch') }}
          </Button>
        </template>
      </EmptyState>

      <ScrollArea v-else class="flex-1 min-h-0">
        <TooltipProvider>
          <div class="p-3 space-y-2">
            <article
              v-for="entry in filteredEntries"
              :key="entry.id"
              class="rounded-lg border bg-card p-3"
            >
              <div class="flex items-center justify-between gap-2 mb-1.5">
                <div class="flex items-center gap-2 min-w-0">
                  <Badge :variant="entry.query_language === 'logchefql' ? 'default' : 'secondary'" class="text-[10px] px-1.5 py-0 h-4 shrink-0">
                    {{ getQueryLanguageLabel(entry.query_language) }}
                  </Badge>
                  <span class="text-xs font-medium text-foreground/80 truncate">
                    {{ sourceLabel(entry.source_id) }}
                  </span>
                </div>
                <span class="text-[11px] text-muted-foreground shrink-0">
                  {{ formatHistoryTimeAgo(entry.created_at, preferencesStore.zone, nowMs, locale) }}
                </span>
              </div>

              <pre
                :id="`${panelId}-query-${entry.id}`"
                class="text-xs font-mono text-foreground/70 leading-snug wrap-anywhere"
                :class="expandedEntries.has(entry.id) ? 'max-h-64 overflow-y-auto whitespace-pre-wrap' : 'line-clamp-2 whitespace-normal'"
                :tabindex="expandedEntries.has(entry.id) ? 0 : undefined"
              >{{ queryLabel(entry) }}</pre>

              <div class="flex flex-wrap items-center gap-x-3 mt-1.5 text-[11px] text-muted-foreground">
                <span class="inline-flex items-center gap-1">
                  <Clock class="w-3 h-3" />
                  {{ formatHistoryDuration(entry.duration_ms, locale) }}
                </span>
                <span class="inline-flex items-center gap-1">
                  <Rows3 class="w-3 h-3" />
                  {{ t('explore.rowCount', { count: entry.row_count }, entry.row_count) }}
                </span>
                <div class="ml-auto flex items-center gap-1">
                  <Button
                    v-if="isExpandable(entry)"
                    type="button"
                    variant="ghost"
                    size="sm"
                    class="h-7 px-2 text-xs"
                    :aria-expanded="expandedEntries.has(entry.id)"
                    :aria-controls="`${panelId}-query-${entry.id}`"
                    @click="toggleEntry(entry.id)"
                  >
                    {{ expandedEntries.has(entry.id) ? t('ui.hideFullQuery') : t('ui.showFullQuery') }}
                  </Button>
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <Button type="button" variant="ghost" size="icon-sm" class="size-7" :aria-label="t('ui.rerunHistoryQuery')" @click="rerun(entry)">
                        <Play class="size-3.5" aria-hidden="true" />
                      </Button>
                    </TooltipTrigger>
                    <TooltipContent side="left">{{ t('ui.rerunHistoryQuery') }}</TooltipContent>
                  </Tooltip>
                </div>
              </div>
            </article>
          </div>
        </TooltipProvider>
      </ScrollArea>

      <div v-if="!isLoading && !error && filteredEntries.length > 0" class="p-3 border-t text-[11px] text-muted-foreground">
        {{
          searchTerm
            ? t('ui.historyMatchCount', { shown: filteredEntries.length, total: entries.length })
            : t('explore.recentQueries', { count: entries.length }, entries.length)
        }}
      </div>
    </SheetContent>
  </Sheet>
</template>

<script setup lang="ts">
import { useI18n } from "vue-i18n";

import { computed, nextTick, ref, useId, watch } from "vue";
import { useRouter } from "vue-router";
import {
  Sheet,
  SheetContent,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from "@/components/ui/sheet";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";
import { History, Clock, Play, Rows3, Search } from "lucide-vue-next";
import { EmptyState, LoadingState, SearchInput } from "@/components/layout";
import { exploreApi, type QueryHistoryRecord } from "@/api/explore";
import { isSuccessResponse } from "@/api/types";
import { formatErrorMessage } from "@/api/error-handler";
import { getQueryLanguageLabel } from "@/lib/queryMetadata";
import {
  buildHistoryRerunQuery,
  formatHistoryTimeAgo,
  formatHistoryDuration,
} from "@/lib/queryHistory";
import { useSourcesStore } from "@/stores/sources";
import { usePreferencesStore } from "@/stores/preferences";

const { t, locale } = useI18n();

// Matches models.QueryHistoryMaxLimit so the search covers all retained entries.
const HISTORY_LIMIT = 200;

const router = useRouter();
const sourcesStore = useSourcesStore();
const preferencesStore = usePreferencesStore();

const isOpen = ref(false);
const isLoading = ref(false);
const error = ref<string | null>(null);
const entries = ref<QueryHistoryRecord[]>([]);
const panelId = useId();
const search = ref("");
const expandedEntries = ref(new Set<number>());
const searchInput = ref<InstanceType<typeof SearchInput> | null>(null);

// About what the two collapsed lines show. Longer queries get the expand
// toggle, and a search match past this point opens its entry.
const PREVIEW_CHARS = 60;

// The collapsed preview shows line breaks as spaces, so the search does too.
function normalize(text: string): string {
  return text.replace(/\s+/g, " ").trim().toLowerCase();
}

function queryLabel(entry: QueryHistoryRecord): string {
  return entry.query_text?.trim() ? entry.query_text : t("ui.historyDefaultQuery");
}

function isExpandable(entry: QueryHistoryRecord): boolean {
  const text = entry.query_text?.trim() ?? "";
  return text.includes("\n") || text.length > PREVIEW_CHARS;
}

const searchTerm = computed(() => normalize(search.value));
const filteredEntries = computed(() => {
  const term = searchTerm.value;
  if (!term) return entries.value;

  return entries.value.filter((entry) =>
    [queryLabel(entry), sourceLabel(entry.source_id), getQueryLanguageLabel(entry.query_language)].some(
      (value) => normalize(value).includes(term),
    ),
  );
});

watch(searchTerm, (term) => {
  const hidden = term
    ? filteredEntries.value.filter((entry) => {
        const at = normalize(entry.query_text ?? "").indexOf(term);
        return isExpandable(entry) && at >= 0 && at + term.length > PREVIEW_CHARS;
      })
    : [];
  expandedEntries.value = new Set(hidden.map((entry) => entry.id));
});
// Snapshot "now" when the list loads so relative times render consistently.
const nowMs = ref(Date.now());

async function loadHistory() {
  isLoading.value = true;
  error.value = null;
  try {
    const response = await exploreApi.getMyQueryHistory(HISTORY_LIMIT);
    if (isSuccessResponse(response)) {
      entries.value = response.data ?? [];
      nowMs.value = Date.now();
    } else {
      error.value = response.message || "Failed to load query history.";
    }
  } catch (err: unknown) {
    error.value = formatErrorMessage(err, "Failed to load query history.");
  } finally {
    isLoading.value = false;
  }
  if (isOpen.value && !error.value && entries.value.length > 0) focusSearch();
}

// Best-effort source name resolution. Cross-team entries may reference sources
// not in the currently loaded lists, so fall back to a stable "Source #id".
function sourceLabel(sourceId: number): string {
  const source =
    sourcesStore.getSourceById(sourceId) || sourcesStore.getTeamSourceById(sourceId);
  return source?.name || `Source #${sourceId}`;
}

function focusSearch() {
  void nextTick(() => (searchInput.value?.$el as HTMLElement | undefined)?.querySelector("input")?.focus());
}

function clearSearch() {
  search.value = "";
  focusSearch();
}

function toggleEntry(id: number) {
  if (expandedEntries.value.has(id)) {
    expandedEntries.value.delete(id);
  } else {
    expandedEntries.value.add(id);
  }
}

function rerun(entry: QueryHistoryRecord) {
  isOpen.value = false;
  const query = buildHistoryRerunQuery(entry);
  router.push({ path: "/logs/explore", query }).catch((err: any) => {
    // Re-running the query that's already loaded is a duplicate navigation;
    // that's harmless — the current results already reflect it.
    if (err?.name !== "NavigationDuplicated") {
      console.error("Failed to re-run query from history:", err);
    }
  });
}

// Fetch fresh each time the panel opens so it reflects server state (and any
// queries run on other devices).
watch(isOpen, (open) => {
  if (open) {
    search.value = "";
    expandedEntries.value.clear();
    void loadHistory();
  }
});
</script>
