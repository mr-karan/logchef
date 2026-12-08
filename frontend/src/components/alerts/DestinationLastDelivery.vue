<script setup lang="ts">
import { computed } from "vue";
import { useI18n } from "vue-i18n";
import type { DestinationDelivery } from "@/api/notificationDestinations";

const props = defineProps<{ delivery?: DestinationDelivery }>();
const { t } = useI18n();

// A clean sent delivery needs no line; a failed, interrupted or partly refused one shows its error.
const label = computed(() => {
  const d = props.delivery;
  if (!d) return "";
  if (d.status === "failed") return t("destinations.lastDeliveryFailed");
  if (d.status === "unknown") return t("destinations.lastDeliveryInterrupted");
  return d.error ? t("destinations.lastDeliveryPartial") : "";
});
</script>

<template>
  <div v-if="label" class="mt-1 space-y-0.5 text-xs" role="status">
    <p :class="delivery?.status === 'sent' ? 'text-amber-700 dark:text-amber-400' : 'text-destructive'">{{ label }}</p>
    <p v-if="delivery?.error" class="text-muted-foreground break-words">{{ delivery.error }}</p>
  </div>
</template>
