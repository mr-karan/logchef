<script setup lang="ts">
import { computed, nextTick, ref, type HTMLAttributes } from "vue";
import { useI18n } from "vue-i18n";
import { ChevronLeft, ChevronRight, ChevronsLeft, ChevronsRight } from "lucide-vue-next";
import { Button } from "@/components/ui/button";
import { LIST_PAGE_SIZE } from "@/composables/useTableSearchSort";
import { cn } from "@/lib/utils";

// Page controls for a list from useTableSearchSort. Place it right after the
// list. It renders nothing while the list fits on one page. It sticks to the
// bottom edge of the scroll area, over the 0.75rem padding of the page scroller.
const props = defineProps<{ total: number; class?: HTMLAttributes["class"] }>();
const page = defineModel<number>("page", { required: true });

const { t, locale } = useI18n();
const root = ref<HTMLElement | null>(null);

const lastPage = computed(() => Math.ceil(props.total / LIST_PAGE_SIZE) - 1);
const range = computed(() => ({
  start: (page.value * LIST_PAGE_SIZE + 1).toLocaleString(locale.value),
  end: Math.min((page.value + 1) * LIST_PAGE_SIZE, props.total).toLocaleString(locale.value),
  total: props.total.toLocaleString(locale.value),
}));
const steps = computed(() => [
  { label: t("ui.goToFirstPage"), icon: ChevronsLeft, target: 0, atEnd: page.value === 0 },
  { label: t("ui.goToPreviousPage"), icon: ChevronLeft, target: page.value - 1, atEnd: page.value === 0 },
  { label: t("ui.goToNextPage"), icon: ChevronRight, target: page.value + 1, atEnd: page.value === lastPage.value },
  { label: t("ui.goToLastPage"), icon: ChevronsRight, target: lastPage.value, atEnd: page.value === lastPage.value },
]);

async function go(step: { target: number; atEnd: boolean }) {
  if (step.atEnd) return;
  page.value = step.target;
  await nextTick();
  const list = root.value?.previousElementSibling;
  (list?.querySelector("thead") ?? list?.firstElementChild)?.scrollIntoView({ block: "nearest" });
}
</script>

<template>
  <div
    v-if="total > LIST_PAGE_SIZE"
    ref="root"
    :class="cn('sticky -bottom-3 flex items-center justify-end gap-1 rounded-b-md border-t bg-background px-2 py-1.5', props.class)"
  >
    <span role="status" class="mr-1 text-xs tabular-nums text-muted-foreground">
      {{ t("explore.resultRange", range) }}
    </span>
    <!-- aria-disabled, not disabled: a disabled button would drop keyboard focus on the last page. -->
    <Button
      v-for="step in steps"
      :key="step.label"
      type="button"
      variant="ghost"
      size="icon"
      class="h-7 w-7 aria-disabled:opacity-50"
      :aria-label="step.label"
      :title="step.label"
      :aria-disabled="step.atEnd"
      @click="go(step)"
    >
      <component :is="step.icon" class="h-3.5 w-3.5" />
    </Button>
  </div>
</template>
