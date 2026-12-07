<script setup lang="ts">
import { computed, ref, watch } from "vue";
import { useI18n } from "vue-i18n";
import { Loader2 } from "lucide-vue-next";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import ConfirmDialog from "@/components/ui/ConfirmDialog.vue";
import { usersApi } from "@/api/users";
import { useApiQuery } from "@/composables/useApiQuery";
import type { User } from "@/types";
import PasswordProblem from "@/components/auth/PasswordProblem.vue";
import { localPasswordProblem, MIN_LOCAL_PASSWORD_LENGTH } from "@/lib/localPassword";

// Sets or resets a user's local password. Saving ends all of the user's
// sessions, so it asks for confirmation first. The password goes straight to
// the API, never through a Pinia action that devtools would record, and is
// cleared whenever the dialog opens or closes and after every save.
const props = defineProps<{ open: boolean; user: User | null }>();
const emit = defineEmits<{ (e: "update:open", value: boolean): void }>();

const { t } = useI18n();
const { execute } = useApiQuery<{ message: string }>();

const password = ref("");
const confirmation = ref("");
const touched = ref(false);
const confirming = ref(false);
const saving = ref(false);

const problem = computed(() => localPasswordProblem(password.value, confirmation.value));
const userName = computed(() => props.user?.full_name || props.user?.email || "");

function clear() {
  password.value = "";
  confirmation.value = "";
  touched.value = false;
  confirming.value = false;
}

watch(() => [props.open, props.user?.id], clear);

function requestSave() {
  touched.value = true;
  if (problem.value) return;
  confirming.value = true;
}

async function save() {
  if (!props.user || problem.value) return;
  const id = String(props.user.id);
  const value = password.value;
  saving.value = true;
  let success = false;
  try {
    const result = await execute(() => usersApi.setUserPassword(id, value), {
      successMessage: t("access.passwordSet"),
    });
    success = result.success;
  } finally {
    saving.value = false;
    clear();
  }
  if (success) emit("update:open", false);
}
</script>

<template>
  <Dialog :open="open" @update:open="(v) => emit('update:open', v)">
    <DialogContent class="sm:max-w-[425px]" data-testid="set-password-dialog">
      <DialogHeader>
        <DialogTitle>{{ t("access.setPasswordTitle", { name: userName }) }}</DialogTitle>
        <DialogDescription>{{ t("access.setPasswordDescription", { min: MIN_LOCAL_PASSWORD_LENGTH }) }}</DialogDescription>
      </DialogHeader>
      <form class="grid gap-4 py-2" @submit.prevent="requestSave">
        <div class="grid gap-2">
          <Label for="set-password">{{ t("settings.newPassword") }}</Label>
          <Input
            id="set-password"
            v-model="password"
            type="password"
            autocomplete="new-password"
            required
            :disabled="saving"
          />
        </div>
        <div class="grid gap-2">
          <Label for="set-password-confirm">{{ t("access.confirmPassword") }}</Label>
          <Input
            id="set-password-confirm"
            v-model="confirmation"
            type="password"
            autocomplete="new-password"
            required
            :disabled="saving"
          />
        </div>
        <PasswordProblem v-if="touched" :problem="problem" />
        <DialogFooter>
          <Button type="button" variant="outline" :disabled="saving" @click="emit('update:open', false)">
            {{ t("ui.cancel") }}
          </Button>
          <Button type="submit" :disabled="saving" data-testid="set-password-submit">
            <Loader2 v-if="saving" class="mr-2 h-4 w-4 animate-spin" />
            {{ t("access.setPassword") }}
          </Button>
        </DialogFooter>
      </form>
    </DialogContent>
  </Dialog>

  <ConfirmDialog
    :open="confirming"
    :title="t('access.setPasswordConfirmTitle')"
    :description="t('access.setPasswordConfirmDescription', { name: userName })"
    :confirm-text="t('access.setPassword')"
    destructive
    @update:open="(v) => { confirming = v }"
    @confirm="save"
  />
</template>
