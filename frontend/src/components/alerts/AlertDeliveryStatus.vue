<script setup lang="ts">
import { computed } from "vue";
import { useI18n } from "vue-i18n";
import { Badge } from "@/components/ui/badge";
import type { AlertDelivery, AlertHistoryEntry } from "@/api/alerts";

const props = defineProps<{ entry: AlertHistoryEntry }>();
const { t } = useI18n();

// A clean sent delivery needs no line. The others show their state and last error, including
// a sent one with an error: an Alertmanager that refused what another accepted.
const unsettled = computed(() => (props.entry.deliveries ?? []).filter((delivery) => delivery.status !== "sent" || !!delivery.last_error));

function target(delivery: AlertDelivery): string {
  if (!delivery.recipient || delivery.recipient.startsWith("user:")) return delivery.destination_name;
  return `${delivery.destination_name} (${delivery.recipient})`;
}

function pending(delivery: AlertDelivery): boolean {
  return delivery.status === "pending" || delivery.status === "attempting";
}

function statusText(delivery: AlertDelivery): string {
  if (delivery.status === "sent") return t("alerts.deliveryPartial");
  if (pending(delivery)) return t("alerts.delivering");
  return delivery.status === "unknown" ? t("alerts.deliveryInterrupted") : t("alerts.deliveryFailed");
}
</script>

<template>
  <ul v-if="unsettled.length" class="space-y-1 text-sm" role="status">
    <li v-for="(delivery, index) in unsettled" :key="`${delivery.destination_id}:${delivery.recipient}:${delivery.event}:${index}`" class="space-y-0.5">
      <div class="flex flex-wrap items-center gap-2">
        <span class="font-medium break-all">{{ target(delivery) }}</span>
        <Badge :variant="delivery.status === 'sent' ? 'outline' : pending(delivery) ? 'secondary' : 'destructive'">{{ statusText(delivery) }}</Badge>
      </div>
      <p v-if="delivery.last_error" class="text-muted-foreground break-words whitespace-pre-line">{{ delivery.last_error }}</p>
    </li>
  </ul>
</template>
