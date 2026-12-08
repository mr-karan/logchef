<script setup lang="ts">
import { onMounted, ref } from "vue";
import { useI18n } from "vue-i18n";
import { ArrowUpCircle, ExternalLink } from "lucide-vue-next";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { adminApi } from "@/api/admin";
import { isSuccessResponse } from "@/api/types";

const { t } = useI18n();

const available = ref<{ version: string; url: string } | null>(null);

onMounted(async () => {
  try {
    const res = await adminApi.getUpdateStatus();
    if (isSuccessResponse(res) && res.data?.available_version && res.data.release_notes_url) {
      available.value = { version: res.data.available_version, url: res.data.release_notes_url };
    }
  } catch {
    // Optional: no notice when the status is unavailable.
  }
});
</script>

<template>
  <Alert v-if="available" data-testid="update-notice" class="py-2.5">
    <ArrowUpCircle />
    <AlertDescription class="flex flex-wrap items-center gap-x-3 gap-y-1 text-foreground">
      <span>{{ t("admin.updateAvailable", { version: available.version }) }}</span>
      <a
        :href="available.url"
        target="_blank"
        rel="noopener noreferrer"
        class="inline-flex items-center gap-1 font-medium text-primary underline-offset-4 hover:underline"
      >
        {{ t("admin.updateReleaseNotes") }}
        <ExternalLink class="h-3.5 w-3.5" />
      </a>
    </AlertDescription>
  </Alert>
</template>
