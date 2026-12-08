<script setup lang="ts">
import { computed, reactive, ref } from "vue";
import { useI18n } from "vue-i18n";
import { Loader2 } from "lucide-vue-next";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import type { TeamMember } from "@/api/teams";
import type {
  AlertmanagerAuth,
  DestinationRequest,
  DestinationScope,
  DestinationTestRequest,
  DestinationTestResult,
  DestinationType,
  NotificationDestination,
} from "@/api/notificationDestinations";
import { useNotificationDestinationsStore } from "@/stores/notificationDestinations";

const props = defineProps<{
  teamMembers: TeamMember[];
  /** The team a new team-scoped destination belongs to. */
  teamId: number | null;
  /** The destination to edit; absent creates one. */
  destination?: NotificationDestination | null;
  /** A destination to copy into a new one. Its secret is not copied. */
  copyOf?: NotificationDestination | null;
}>();

const emit = defineEmits<{
  (e: "saved", destination: NotificationDestination): void;
  (e: "cancel"): void;
}>();

const { t } = useI18n();
const store = useNotificationDestinationsStore();

const editing = computed(() => props.destination ?? null);
const base = props.destination ?? props.copyOf ?? null;
const form = reactive({
  name: props.copyOf ? t("common.copyName", { name: props.copyOf.name }) : base?.name ?? "",
  type: (base?.type ?? "webhook") as DestinationType,
  scope: (base?.scope ?? "private") as DestinationScope,
  userIds: [...(base?.config.user_ids ?? [])],
  addresses: (base?.config.addresses ?? []).join(", "),
  // The API never returns the URL or routing key; on edit a blank one keeps the stored one.
  url: "",
  routingKey: "",
  // A new webhook gets version 2; a saved one keeps its version until changed here.
  payloadVersion: String(base?.config.payload_version ?? 2),
  // Alertmanager: one base URL and one name=value label per line.
  alertmanagerURLs: (base?.config.urls ?? []).join("\n"),
  labels: Object.entries(base?.config.labels ?? {}).map(([name, value]) => `${name}=${value}`).join("\n"),
  auth: (base?.config.auth || "none") as AlertmanagerAuth | "none",
  credential: "",
  isActive: base?.is_active ?? true,
});
const error = ref<string | null>(null);
const saving = ref(false);
const testing = ref(false);
const testResults = ref<DestinationTestResult[] | null>(null);

// A team destination keeps its team; a new one joins the team the form was opened in.
const teamFor = computed(() => (base?.scope === "team" && base.team_id ? base.team_id : props.teamId));

const scopes = computed(() => {
  const options: Array<{ value: DestinationScope; label: string }> = [
    { value: "private", label: t("destinations.scopePrivate") },
  ];
  if (teamFor.value) options.push({ value: "team", label: t("destinations.scopeTeam") });
  options.push({ value: "global", label: t("destinations.scopeGlobal") });
  return options;
});

function request(): DestinationRequest {
  const base = {
    name: form.name.trim(),
    type: form.type,
    scope: form.scope,
    team_id: form.scope === "team" && teamFor.value ? teamFor.value : undefined,
    is_active: form.isActive,
  };
  if (form.type === "email") {
    const addresses = form.addresses.split(/[\s,]+/).map(a => a.trim()).filter(Boolean);
    return { ...base, config: { user_ids: [...form.userIds], addresses }, secret: "" };
  }
  if (form.type === "slack") return { ...base, config: {}, secret: form.url.trim() };
  if (form.type === "pagerduty") return { ...base, config: {}, secret: form.routingKey.trim() };
  if (form.type === "alertmanager") {
    const urls = lines(form.alertmanagerURLs);
    const labels = Object.fromEntries(lines(form.labels).map((line) => {
      const at = line.indexOf("=");
      return at < 0 ? [line, ""] : [line.slice(0, at).trim(), line.slice(at + 1).trim()];
    }));
    const auth = form.auth === "none" ? "" : form.auth;
    return { ...base, config: { urls, labels, auth }, secret: auth ? form.credential.trim() : "" };
  }
  return { ...base, config: { payload_version: Number(form.payloadVersion) }, secret: form.url.trim() };
}

function lines(text: string): string[] {
  return text.split("\n").map((line) => line.trim()).filter(Boolean);
}

// Webhook and Slack destinations send to a URL; email ones to recipients.
const sendsToURL = computed(() => form.type === "webhook" || form.type === "slack");
const urlPlaceholder = computed(() =>
  form.type === "slack" ? "https://hooks.slack.com/services/..." : "https://api.example.com/hooks/...",
);

// The secret the form holds for its type; email destinations have none.
const typedSecret = computed(() => {
  if (form.type === "pagerduty") return form.routingKey.trim();
  if (form.type === "alertmanager") return form.credential.trim();
  return form.url.trim();
});

// The scheme and host of a URL, or "" when it does not parse.
function origin(raw: string): string {
  try {
    const url = new URL(raw);
    return `${url.protocol}//${url.host}`.toLowerCase();
  } catch {
    return "";
  }
}

// A saved Alertmanager credential is kept while the auth stays the same and every URL
// keeps a scheme and host a saved URL has, so it never goes to a host it was not saved for.
const keepsCredential = computed(() => {
  const saved = editing.value;
  if (!saved?.has_secret || saved.config.auth !== form.auth) return false;
  const savedOrigins = new Set((saved.config.urls ?? []).map(origin));
  return lines(form.alertmanagerURLs).every((url) => origin(url) !== "" && savedOrigins.has(origin(url)));
});

// A credential sent to an http:// URL crosses the network in the clear.
const sendsCredentialInClear = computed(
  () => form.auth !== "none" && lines(form.alertmanagerURLs).some((url) => url.toLowerCase().startsWith("http://")),
);

const canSubmit = computed(() => {
  if (!form.name.trim()) return false;
  if (form.type === "alertmanager") {
    if (lines(form.alertmanagerURLs).length === 0) return false;
    return form.auth === "none" || typedSecret.value !== "" || keepsCredential.value;
  }
  if (form.type !== "email") return !!editing.value || typedSecret.value !== "";
  return form.userIds.length > 0 || form.addresses.trim() !== "";
});

// Recipients the member list does not show, such as users of another team,
// stay listed so they can be removed.
const otherRecipients = computed(() => form.userIds.filter((id) => !props.teamMembers.some((m) => m.user_id === id)));

function toggleUser(userId: number, checked: boolean) {
  form.userIds = checked ? [...form.userIds, userId] : form.userIds.filter(id => id !== userId);
}

// A saved destination with no new URL, key or credential is tested by id, so the stored one
// is used, with the payload version or Alertmanager settings the form shows.
function testPayload(): DestinationTestRequest {
  const saved = editing.value;
  if (!saved || form.type === "email" || typedSecret.value) return request();
  // Without auth nothing is stored that the form lacks, so the form's URLs and labels are tested.
  if (form.type === "alertmanager" && form.auth === "none") return request();
  // With the stored credential, the edited URLs, labels and auth are tested.
  if (form.type === "alertmanager") {
    const { urls, labels, auth } = request().config;
    return { id: saved.id, config: { urls, labels, auth } };
  }
  const version = Number(form.payloadVersion);
  if (form.type === "webhook" && version !== saved.config.payload_version) return { id: saved.id, config: { payload_version: version } };
  return { id: saved.id };
}

async function sendTest() {
  testing.value = true;
  error.value = null;
  testResults.value = null;
  const result = await store.testDestination(testPayload());
  if (result.success && result.data) testResults.value = result.data.results;
  else error.value = result.error?.message || t("destinations.testFailed");
  testing.value = false;
}

async function save() {
  saving.value = true;
  error.value = null;
  const result = editing.value
    ? await store.updateDestination(editing.value.id, request())
    : await store.createDestination(request());
  if (result.success && result.data) emit("saved", result.data);
  else error.value = result.error?.message || t("destinations.saveFailed");
  saving.value = false;
}
</script>

<template>
  <form class="space-y-4" @submit.prevent="save">
    <div class="space-y-2">
      <Label for="destination-name">{{ t("destinations.name") }}</Label>
      <Input id="destination-name" v-model="form.name" />
    </div>

    <div class="grid gap-4 md:grid-cols-2">
      <div class="space-y-2">
        <Label>{{ t("destinations.type") }}</Label>
        <Select v-model="form.type" :disabled="!!editing">
          <SelectTrigger class="w-full"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="webhook">{{ t("destinations.typeWebhook") }}</SelectItem>
            <SelectItem value="slack">{{ t("destinations.typeSlack") }}</SelectItem>
            <SelectItem value="pagerduty">{{ t("destinations.typePagerDuty") }}</SelectItem>
            <SelectItem value="alertmanager">{{ t("destinations.typeAlertmanager") }}</SelectItem>
            <SelectItem value="email">{{ t("destinations.typeEmail") }}</SelectItem>
          </SelectContent>
        </Select>
      </div>
      <div class="space-y-2">
        <Label>{{ t("destinations.scope") }}</Label>
        <Select v-model="form.scope">
          <SelectTrigger class="w-full"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem v-for="option in scopes" :key="option.value" :value="option.value">{{ option.label }}</SelectItem>
          </SelectContent>
        </Select>
      </div>
    </div>

    <div v-if="sendsToURL" class="space-y-2">
      <Label for="destination-url">{{ form.type === "slack" ? t("destinations.slackURL") : t("destinations.webhookURL") }}</Label>
      <Input
        id="destination-url"
        v-model="form.url"
        type="url"
        :placeholder="editing?.secret_hint ? t('destinations.keepURL', { host: editing.secret_hint }) : urlPlaceholder"
        autocomplete="off"
      />
    </div>

    <div v-else-if="form.type === 'pagerduty'" class="space-y-2">
      <Label for="destination-routing-key">{{ t("destinations.routingKey") }}</Label>
      <Input
        id="destination-routing-key"
        v-model="form.routingKey"
        type="password"
        :placeholder="editing?.secret_hint ? t('destinations.keepRoutingKey', { hint: editing.secret_hint }) : ''"
        autocomplete="off"
      />
    </div>

    <template v-else-if="form.type === 'alertmanager'">
      <div class="space-y-2">
        <Label for="destination-alertmanager-urls">{{ t("destinations.alertmanagerURLs") }}</Label>
        <Textarea id="destination-alertmanager-urls" v-model="form.alertmanagerURLs" rows="2" placeholder="https://alertmanager-0.example.com&#10;https://alertmanager-1.example.com" />
      </div>
      <div class="space-y-2">
        <Label for="destination-labels">{{ t("destinations.labels") }}</Label>
        <Textarea id="destination-labels" v-model="form.labels" rows="2" placeholder="team=payments" />
      </div>
      <div class="grid gap-4 md:grid-cols-2">
        <div class="space-y-2">
          <Label>{{ t("destinations.auth") }}</Label>
          <Select v-model="form.auth">
            <SelectTrigger class="w-full"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="none">{{ t("destinations.authNone") }}</SelectItem>
              <SelectItem value="bearer">{{ t("destinations.authBearer") }}</SelectItem>
              <SelectItem value="basic">{{ t("destinations.authBasic") }}</SelectItem>
            </SelectContent>
          </Select>
        </div>
        <div v-if="form.auth !== 'none'" class="space-y-2">
          <Label for="destination-credential">{{ t("destinations.credential") }}</Label>
          <Input
            id="destination-credential"
            v-model="form.credential"
            type="password"
            :placeholder="keepsCredential ? t('destinations.keepCredential') : form.auth === 'basic' ? 'user:password' : ''"
            autocomplete="off"
          />
        </div>
      </div>
      <p v-if="sendsCredentialInClear" id="destination-insecure-credential" role="alert" class="text-xs text-amber-700 dark:text-amber-400">
        {{ t("destinations.insecureCredential") }}
      </p>
    </template>

    <template v-else>
      <div class="space-y-2">
        <Label>{{ t("destinations.recipients") }}</Label>
        <div class="max-h-40 space-y-2 overflow-y-auto rounded-md border p-2">
          <label v-for="member in teamMembers" :key="member.user_id" class="flex items-center gap-2 text-sm">
            <Checkbox :model-value="form.userIds.includes(member.user_id)" @update:model-value="(value) => toggleUser(member.user_id, value === true)" />
            <span>{{ member.full_name || member.email }}</span>
          </label>
          <label v-for="id in otherRecipients" :key="`other-${id}`" class="flex items-center gap-2 text-sm">
            <Checkbox :model-value="true" @update:model-value="(value) => toggleUser(id, value === true)" />
            <span class="text-muted-foreground">{{ t("destinations.unknownUser", { id }) }}</span>
          </label>
        </div>
      </div>
      <div class="space-y-2">
        <Label for="destination-addresses">{{ t("destinations.addresses") }}</Label>
        <Textarea id="destination-addresses" v-model="form.addresses" rows="2" placeholder="oncall@example.com" />
      </div>
    </template>

    <div v-if="form.type === 'webhook'" class="space-y-2">
      <Label>{{ t("destinations.payloadVersion") }}</Label>
      <Select v-model="form.payloadVersion">
        <SelectTrigger class="w-full"><SelectValue /></SelectTrigger>
        <SelectContent>
          <SelectItem value="2">{{ t("destinations.payloadVersion2") }}</SelectItem>
          <SelectItem value="1">{{ t("destinations.payloadVersion1") }}</SelectItem>
        </SelectContent>
      </Select>
    </div>

    <label v-if="editing" class="flex items-center gap-2 text-sm">
      <Switch v-model="form.isActive" />
      {{ t("ui.active") }}
    </label>

    <p v-if="error" class="text-sm text-destructive">{{ error }}</p>
    <ul v-if="testResults" class="space-y-1 text-sm">
      <li v-for="(result, index) in testResults" :key="index" :class="result.ok ? 'text-muted-foreground' : 'text-destructive'">
        {{ result.target }}: {{ result.ok ? t("destinations.testSent") : result.error }}
      </li>
    </ul>

    <div class="flex justify-end gap-2">
      <Button type="button" variant="ghost" @click="emit('cancel')">{{ t("ui.cancel") }}</Button>
      <Button type="button" variant="outline" :disabled="!canSubmit || testing" @click="sendTest">
        <Loader2 v-if="testing" class="mr-2 h-4 w-4 animate-spin" />
        {{ t("destinations.test") }}
      </Button>
      <Button type="submit" :disabled="!canSubmit || saving">
        <Loader2 v-if="saving" class="mr-2 h-4 w-4 animate-spin" />
        {{ editing ? t("destinations.update") : t("destinations.save") }}
      </Button>
    </div>
  </form>
</template>
