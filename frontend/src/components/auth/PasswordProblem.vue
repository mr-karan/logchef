<script setup lang="ts">
import { computed } from "vue";
import { useI18n } from "vue-i18n";
import {
  MAX_LOCAL_PASSWORD_BYTES,
  MIN_LOCAL_PASSWORD_LENGTH,
  type LocalPasswordProblem,
} from "@/lib/localPassword";

// The message for a new password that breaks the local-auth rules.
const props = defineProps<{ problem: LocalPasswordProblem | null }>();
const { t } = useI18n();

const message = computed(() => {
  switch (props.problem) {
    case "tooShort": return t("settings.passwordTooShort", { min: MIN_LOCAL_PASSWORD_LENGTH });
    case "tooLong": return t("settings.passwordTooLong", { max: MAX_LOCAL_PASSWORD_BYTES });
    case "mismatch": return t("settings.passwordsDoNotMatch");
    default: return "";
  }
});
</script>

<template>
  <p v-if="message" class="text-sm text-destructive" role="alert" data-testid="password-problem">{{ message }}</p>
</template>
