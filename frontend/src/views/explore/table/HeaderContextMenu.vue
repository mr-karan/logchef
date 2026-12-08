<script setup lang="ts">
// The context menu of the table header. The table records which header was
// right-clicked (or had the context-menu key pressed) in `target`, like the
// cell menu does for the body.
import { useI18n } from 'vue-i18n'
import {
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuPortal,
  ContextMenuRoot,
  ContextMenuTrigger,
} from 'reka-ui'
import { EyeOff } from 'lucide-vue-next'

export interface HeaderMenuTarget {
  column: string
  // False for the last shown column, so the table never goes blank.
  canHide: boolean
}

defineProps<{ target: HeaderMenuTarget | null }>()

const emit = defineEmits<{
  (e: 'hide', column: string): void
}>()

const { t } = useI18n()

const itemClass = 'flex cursor-default select-none items-center gap-2 rounded-sm px-2 py-1.5 text-sm outline-hidden data-[highlighted]:bg-accent data-[highlighted]:text-accent-foreground data-[disabled]:pointer-events-none data-[disabled]:opacity-50 [&_svg]:size-3.5 [&_svg]:text-muted-foreground'
</script>

<template>
  <ContextMenuRoot :modal="false">
    <ContextMenuTrigger as-child>
      <slot />
    </ContextMenuTrigger>
    <ContextMenuPortal>
      <ContextMenuContent
        v-if="target"
        data-header-menu
        class="bg-popover text-popover-foreground z-50 min-w-[12rem] max-w-[24rem] overflow-hidden rounded-md border p-1 shadow-md"
      >
        <ContextMenuItem :class="itemClass" :disabled="!target.canHide" data-hide-column @select="emit('hide', target.column)">
          <EyeOff /> <span class="truncate">{{ t('explore.hideColumn') }}</span>
        </ContextMenuItem>
      </ContextMenuContent>
    </ContextMenuPortal>
  </ContextMenuRoot>
</template>
