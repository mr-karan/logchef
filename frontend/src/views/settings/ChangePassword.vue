<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import { useI18n } from "vue-i18n";
import { AlertTriangle, KeyRound, Loader2 } from "lucide-vue-next";
import { EmptyState, LoadingState, PageHeader, PageSection } from "@/components/layout";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import PasswordProblem from "@/components/auth/PasswordProblem.vue";
import { authApi, type LocalPasswordStatus } from "@/api/auth";
import { isSuccessResponse } from "@/api/types";
import { useApiQuery } from "@/composables/useApiQuery";
import { localPasswordProblem } from "@/lib/localPassword";

// Self-service password change for local-auth accounts. The server keeps this
// session and ends the account's others.
const { t } = useI18n();
const { execute } = useApiQuery<{ message: string }>();

const status = ref<LocalPasswordStatus | null>(null);
const loading = ref(true);
const loadFailed = ref(false);
const current = ref("");
const next = ref("");
const confirmation = ref("");
const touched = ref(false);
const saving = ref(false);

const problem = computed(() => {
  if (next.value && next.value === current.value) return "same" as const;
  return localPasswordProblem(next.value, confirmation.value);
});

// A failed load is not "local auth is off": say it failed and offer a retry.
async function load() {
  loading.value = true;
  loadFailed.value = false;
  try {
    const response = await authApi.getSession();
    if (isSuccessResponse(response)) {
      status.value = response.data?.local_password ?? null;
    } else {
      loadFailed.value = true;
    }
  } catch {
    loadFailed.value = true;
  } finally {
    loading.value = false;
  }
}

onMounted(load);

// Typed passwords never outlive a finished submission, whatever its result.
function clearPasswords() {
  current.value = "";
  next.value = "";
  confirmation.value = "";
  touched.value = false;
}

onBeforeUnmount(clearPasswords);

async function submit() {
  touched.value = true;
  if (!current.value || problem.value) return;
  const [currentValue, nextValue] = [current.value, next.value];
  saving.value = true;
  try {
    await execute(() => authApi.changePassword(currentValue, nextValue), {
      successMessage: t("settings.passwordChanged"),
    });
  } finally {
    saving.value = false;
    clearPasswords();
  }
}
</script>

<template>
  <div class="space-y-6">
    <PageHeader :title="t('routes.password')" />

    <LoadingState v-if="loading" />

    <EmptyState
      v-else-if="loadFailed"
      :icon="AlertTriangle"
      :title="t('ui.failedToLoad')"
      data-testid="password-load-failed"
    >
      <template #action>
        <Button variant="outline" size="sm" data-testid="password-load-retry" @click="load">
          {{ t("ui.retry") }}
        </Button>
      </template>
    </EmptyState>

    <EmptyState
      v-else-if="!status"
      :icon="KeyRound"
      :title="t('settings.passwordUnavailable')"
      data-testid="password-unavailable"
    />

    <EmptyState
      v-else-if="status.managed_by_config"
      :icon="KeyRound"
      :title="t('settings.passwordManagedByConfigTitle')"
      :description="t('settings.passwordManagedByConfig')"
      data-testid="password-managed-by-config"
    />

    <EmptyState
      v-else-if="!status.set"
      :icon="KeyRound"
      :title="t('settings.noLocalPassword')"
      data-testid="password-not-set"
    />

    <PageSection
      v-else
      :title="t('settings.changePassword')"
      :description="t('settings.changePasswordDescription')"
    >
      <form class="max-w-md space-y-4" data-testid="change-password-form" @submit.prevent="submit">
        <div class="grid gap-2">
          <Label for="current-password">{{ t("settings.currentPassword") }}</Label>
          <Input
            id="current-password"
            v-model="current"
            type="password"
            autocomplete="current-password"
            required
            :disabled="saving"
          />
        </div>
        <div class="grid gap-2">
          <Label for="new-password">{{ t("settings.newPassword") }}</Label>
          <Input
            id="new-password"
            v-model="next"
            type="password"
            autocomplete="new-password"
            required
            :disabled="saving"
          />
        </div>
        <div class="grid gap-2">
          <Label for="confirm-new-password">{{ t("settings.confirmNewPassword") }}</Label>
          <Input
            id="confirm-new-password"
            v-model="confirmation"
            type="password"
            autocomplete="new-password"
            required
            :disabled="saving"
          />
        </div>
        <template v-if="touched">
          <p v-if="problem === 'same'" class="text-sm text-destructive" role="alert" data-testid="password-problem">
            {{ t("settings.newPasswordMustDiffer") }}
          </p>
          <PasswordProblem v-else :problem="problem" />
        </template>
        <div class="flex justify-end">
          <Button type="submit" :disabled="saving" data-testid="change-password-submit">
            <Loader2 v-if="saving" class="mr-2 h-4 w-4 animate-spin" />
            {{ t("settings.changePassword") }}
          </Button>
        </div>
      </form>
    </PageSection>
  </div>
</template>
