<script setup lang="ts">
// Shows a field as a table column, or hides it when the table already shows
// it. A shown column keeps the button visible and highlighted.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Columns3 } from 'lucide-vue-next'
import { cn } from '@/lib/utils'

const props = defineProps<{ field: string; shown: boolean }>()
const emit = defineEmits<{ (e: 'toggle'): void }>()

const { t } = useI18n()
const label = computed(() => `${props.shown ? t('explore.hideColumn') : t('explore.addAsColumn')}: ${props.field}`)
</script>

<template>
  <button
    type="button"
    :class="cn(
      'h-5 w-5 flex items-center justify-center rounded flex-shrink-0 hover:bg-background focus-visible:opacity-100 transition-opacity',
      shown ? 'text-primary' : 'opacity-0 group-hover/header:opacity-100 text-muted-foreground hover:text-foreground'
    )"
    :title="label"
    :aria-label="label"
    :aria-pressed="shown"
    data-column-toggle
    @click.stop="emit('toggle')"
  >
    <Columns3 class="h-3 w-3" />
  </button>
</template>
