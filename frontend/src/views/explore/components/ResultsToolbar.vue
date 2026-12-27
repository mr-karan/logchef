<script setup lang="ts">
import { useI18n } from "vue-i18n";

import { computed } from 'vue'
import { Button } from '@/components/ui/button'
import { ChevronUp, ChevronDown, Rows4, TerminalSquare, Download, Braces, Zap } from 'lucide-vue-next'
import { useExploreRuns } from '@/stores/exploreRuns'
import { getNativeQueryLanguageForSource } from '@/lib/queryMetadata'
import { truncationMessage } from '@/utils/truncation'
import GroupBySelector from './GroupBySelector.vue'
import StreamPicker from './StreamPicker.vue'
import ViewPicker from './ViewPicker.vue'
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from '@/components/ui/tooltip'

const { t } = useI18n();

interface FieldInfo {
  name: string
  type: string
  isTimestamp?: boolean
  isSeverity?: boolean
}

interface Props {
  isHistogramVisible: boolean
  availableFields: FieldInfo[]
  displayMode: 'table' | 'compact' | 'json'
  logsCount: number
  queryTimeMs?: number
  isLoading?: boolean
  isExporting?: boolean
  canExport?: boolean
  fastFilterFields?: string[]
  canAddFastFilter?: boolean
  // The rows are an aggregated result, which has its own chart and table toggle.
  aggregated?: boolean
}

withDefaults(defineProps<Props>(), { fastFilterFields: () => [], canAddFastFilter: false, aggregated: false })

const emit = defineEmits<{
  (e: 'toggle-histogram'): void
  (e: 'update:displayMode', mode: 'table' | 'compact' | 'json'): void
  (e: 'export'): void
  (e: 'add-fast-filter', field: string): void
  (e: 'select-view', viewId: number | null): void
  (e: 'reset-view'): void
}>()

const runs = useExploreRuns()

const queryStats = computed(() => runs.results?.stats)
const isHistogramEligible = computed(() => runs.isHistogramEligible)
const isMetricResult = computed(() => {
  const run = runs.shown
  if (run?.query.mode !== 'native' || getNativeQueryLanguageForSource(run.source) !== 'logql') return false
  // Loki's metric frame starts with value and time. Its log frame starts with _time and _msg.
  const columns = run.results?.columns
  return columns?.[0]?.name === 'value' && columns[1]?.name === 'time'
})

const formattedQueryTime = computed(() => {
  const executionTimeMs = queryStats.value?.execution_time_ms
  if (!executionTimeMs) return null
  
  // execution_time_ms is in milliseconds
  if (executionTimeMs < 1000) {
    return `${Math.round(executionTimeMs)}ms`
  }
  return `${(executionTimeMs / 1000).toFixed(2)}s`
})

// A cut result shows its truncation state. A cap that cut nothing shows nothing.
const warningText = computed(() => {
  const message = truncationMessage(queryStats.value)
  return message ? t(message.key, { count: message.count }, message.count) : null
})
</script>

<template>
  <div class="flex items-center justify-between gap-3 h-8 px-3 bg-muted/30 border-b text-xs">
    <!-- Left: Histogram toggle + Stats -->
    <div class="flex min-w-0 items-center gap-3">
      <StreamPicker />
      <!-- Histogram Toggle -->
      <button
        v-if="isHistogramEligible"
        class="flex items-center gap-1 text-muted-foreground hover:text-foreground transition-colors"
        @click="emit('toggle-histogram')"
        :title="isHistogramVisible ? t('ui.hideHistogram') : t('ui.showHistogram')"
      >
        <ChevronUp v-if="isHistogramVisible" class="h-3.5 w-3.5" />
        <ChevronDown v-else class="h-3.5 w-3.5" />
        <span class='font-medium'>{{ t('ui.histogram') }}</span>
      </button>

      <div v-if="isHistogramEligible" class="h-4 w-px bg-border" />

      <!-- Stats -->
      <div class="flex min-w-0 items-center gap-2 overflow-hidden whitespace-nowrap text-muted-foreground">
        <span v-if="isLoading" class='animate-pulse'>{{ t('ui.loading') }}</span>
        <template v-else>
          <span v-if="aggregated || isMetricResult" class="font-medium text-foreground">{{ t('explore.rowCount', { count: logsCount.toLocaleString() }, logsCount) }}</span>
          <template v-else>
            <span class="font-medium text-foreground">{{ logsCount.toLocaleString() }}</span>
            <span>{{ t('ui.logs') }}</span>
          </template>
          <template v-if="formattedQueryTime">
            <span class="text-muted-foreground/50">•</span>
            <span :title="t('pages.queryTimeTooltip', { duration: formattedQueryTime })">{{ formattedQueryTime }}</span>
          </template>
          <template v-if="queryStats?.rows_read !== undefined">
            <span class="text-muted-foreground/50">•</span>
            <span data-rows-scanned :title="t('pages.rowsReadTooltip', { count: queryStats.rows_read.toLocaleString() })">
              {{ t('explore.rowsScanned', { count: queryStats.rows_read.toLocaleString() }) }}
            </span>
          </template>
          <template v-if="warningText">
            <span class="text-muted-foreground/50">•</span>
            <span class="text-amber-600 dark:text-amber-400">{{ warningText }}</span>
          </template>
          <template v-if="fastFilterFields.length">
            <span class="text-muted-foreground/50">•</span>
            <span class="inline-flex items-center gap-1 text-muted-foreground" :title="t('explore.fastFilterTooltip')">
              <Zap class="h-3 w-3 text-amber-500" aria-hidden="true" />
              <span>{{ t('explore.fastFilterLead') }}</span>
              <template v-for="(field, idx) in fastFilterFields" :key="field">
                <button
                  v-if="canAddFastFilter"
                  type="button"
                  class="rounded bg-muted px-1 font-mono text-foreground/80 hover:bg-primary/10 hover:text-primary"
                  :aria-label="t('explore.addFastFilter', { field })"
                  @click="emit('add-fast-filter', field)"
                >{{ field }}</button>
                <code v-else class="rounded bg-muted px-1 text-foreground/80">{{ field }}</code>
                <span v-if="idx < fastFilterFields.length - 1">,</span>
              </template>
            </span>
          </template>
        </template>
      </div>
    </div>

    <!-- Right: Group By + Export + View Toggles. Group By lives here, not centred,
         so it stays put when the stats on the left change width. -->
    <div class="flex shrink-0 items-center gap-1">
      <div v-if="isHistogramEligible && runs.groupBy !== null" class="mr-2">
        <GroupBySelector :available-fields="availableFields" />
      </div>
      <!-- Download Button (only for sources advertising the exports capability) -->
      <TooltipProvider v-if="canExport">
        <Tooltip>
          <TooltipTrigger asChild>
            <Button
              variant="ghost"
              size="sm"
              class="h-7 w-7 p-0"
              :aria-label="isExporting ? t('ui.preparingDownload') : t('ui.downloadResults')"
              @click="emit('export')"
              :disabled="logsCount === 0 || isLoading || isExporting"
            >
              <Download class="h-3.5 w-3.5" />
            </Button>
          </TooltipTrigger>
          <TooltipContent side="bottom">
            <p class='text-xs'>{{ isExporting ? t('ui.preparingDownload') : t('ui.downloadResults') }}</p>
          </TooltipContent>
        </Tooltip>
      </TooltipProvider>

      <div v-if="!aggregated" class="h-4 w-px bg-border mx-1" />

      <ViewPicker :display-mode="displayMode" @select="emit('select-view', $event)" @reset="emit('reset-view')" />

      <!-- View Mode Toggles -->
      <div v-if="!aggregated" class="flex items-center bg-muted rounded-md p-0.5">
        <TooltipProvider>
          <Tooltip>
            <TooltipTrigger asChild>
              <button
                class="h-6 w-6 rounded flex items-center justify-center transition-colors"
                :aria-label="t('ui.compactView')"
                :class="displayMode === 'compact' ? 'bg-background shadow-sm' : 'hover:bg-background/50'"
                @click="emit('update:displayMode', 'compact')"
              >
                <TerminalSquare class="h-3.5 w-3.5" />
              </button>
            </TooltipTrigger>
            <TooltipContent side="bottom">
              <p class='text-xs'>{{ t('ui.compactView') }}</p>
            </TooltipContent>
          </Tooltip>
        </TooltipProvider>

        <TooltipProvider>
          <Tooltip>
            <TooltipTrigger asChild>
              <button
                class="h-6 w-6 rounded flex items-center justify-center transition-colors"
                :aria-label="t('explore.jsonView')"
                :class="displayMode === 'json' ? 'bg-background shadow-sm' : 'hover:bg-background/50'"
                @click="emit('update:displayMode', 'json')"
              >
                <Braces class="h-3.5 w-3.5" />
              </button>
            </TooltipTrigger>
            <TooltipContent side="bottom">
              <p class="text-xs">{{ t('explore.jsonView') }}</p>
            </TooltipContent>
          </Tooltip>
        </TooltipProvider>

        <TooltipProvider>
          <Tooltip>
            <TooltipTrigger asChild>
              <button
                class="h-6 w-6 rounded flex items-center justify-center transition-colors"
                :aria-label="t('ui.tableView')"
                :class="displayMode === 'table' ? 'bg-background shadow-sm' : 'hover:bg-background/50'"
                @click="emit('update:displayMode', 'table')"
              >
                <Rows4 class="h-3.5 w-3.5" />
              </button>
            </TooltipTrigger>
            <TooltipContent side="bottom">
              <p class='text-xs'>{{ t('ui.tableView') }}</p>
            </TooltipContent>
          </Tooltip>
        </TooltipProvider>
      </div>
    </div>
  </div>
</template>
