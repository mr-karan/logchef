<script setup lang="ts">
import { useI18n } from "vue-i18n";
import { computed, nextTick, onMounted, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { useMetaStore } from "@/stores/meta";
import { storeToRefs } from "pinia";
import {
  Lock,
  Pencil,
  Trash2,
  UserPlus,
  X,
  AlertCircle,
  FileSearch,
  Search,
  Database,
  Users,
  Plus,
  FolderInput,
  Pin,
  ShieldCheck,
  CalendarClock,
} from "lucide-vue-next";
import { formatDate } from "@/utils/format";
import {
  PageHeader,
  PageSection,
  EmptyState,
  ListPager,
  LoadingState,
  SortHeader,
  SearchInput,
  RowActionsMenu,
} from "@/components/layout";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import { Badge } from "@/components/ui/badge";
import { Alert, AlertDescription } from "@/components/ui/alert";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import ConfirmDialog from "@/components/ui/ConfirmDialog.vue";
import { DropdownMenuItem } from "@/components/ui/dropdown-menu";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { useToast } from "@/composables/useToast";
import { useTableSearchSort } from "@/composables/useTableSearchSort";
import { TOAST_DURATION } from "@/lib/constants";
import { useCollectionsStore } from "@/stores/collections";
import { useSavedQueriesStore } from "@/stores/savedQueries";
import { useAuthStore } from "@/stores/auth";
import { useTeamPermissions } from "@/composables/useTeamPermissions";
import { useCollectionInvitableUsers } from "@/composables/useCollectionInvitableUsers";
import { useTeamsStore } from "@/stores/teams";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { SearchableSelect, type SearchableItem } from "@/components/ui/searchable-select";
import { Checkbox } from "@/components/ui/checkbox";
import type { CollectionItem, CollectionMember, CollectionRole } from "@/api/collections";
import { canManageLink, canRemoveLink, curatesCollection, linkKindForAdd, linkKindForMove, showsLinkToggle } from "@/utils/collectionLinks";

// The selected collection is supplied by the Library shell so this pane can be
// swapped in place as the rail selection changes — no full-page navigation.
const props = defineProps<{ collectionId: number; focusSection?: "members" }>();
const emit = defineEmits<{ deleted: [id: number] }>();

const router = useRouter();
const metaStore = useMetaStore();
const { toast } = useToast();
const { t } = useI18n();
const store = useCollectionsStore();
const savedQueriesStore = useSavedQueriesStore();
const authStore = useAuthStore();
const teamsStore = useTeamsStore();
const { data } = storeToRefs(store);
const { isGlobalAdmin, canManageCollection } = useTeamPermissions();
const {
  canListAllUsers,
  canInviteToCollection,
  loadCandidates,
  availableUserItems: getAvailableUserItems,
} = useCollectionInvitableUsers();

const membersSectionEl = ref<HTMLElement | null>(null);
const teamsSectionEl = ref<HTMLElement | null>(null);

function scrollToSection(section: "members" | "teams") {
  const target = section === "members" ? membersSectionEl.value : teamsSectionEl.value;
  target?.scrollIntoView?.({ behavior: "smooth", block: "start" });
}

const collectionID = computed(() => props.collectionId);
const collection = computed(() => store.collections.find((c) => c.id === collectionID.value) ?? null);
const items = computed(() => data.value.items[collectionID.value] ?? []);
// No initial sort: items keep their pinned order until a column is clicked.
const {
  search: itemSearch,
  rows: sortedItems,
  sortKey: itemSortKey,
  sortDir: itemSortDir,
  toggleSort: toggleItemSort,
} = useTableSearchSort(items, {
  searchKeys: [(i) => i.query.name, (i) => i.query.source_name],
  sortAccessors: {
    name: (i) => i.query.name.toLowerCase(),
    source: (i) => (i.query.source_name ?? "").toLowerCase(),
    createdBy: (i) => (i.query.created_by_name || i.query.created_by_email || "").toLowerCase(),
    updated: (i) => new Date(i.query.updated_at),
  },
  persistKey: "collection_items",
});
const members = computed(() => data.value.members[collectionID.value] ?? []);
const sharedTeams = computed(() => data.value.teams[collectionID.value] ?? []);

const itemCount = computed(() => items.value.length);
const memberCount = computed(() => members.value.length);
const teamCount = computed(() => sharedTeams.value.length);

// Initials for the member avatar — first + last initial, falling back to the
// first character of whatever identifier we have.
function memberInitials(m: { full_name?: string | null; email?: string | null }): string {
  const source = (m.full_name || m.email || "").trim();
  if (!source) return "?";
  const parts = source.split(/\s+/);
  const first = parts[0]?.[0] ?? "";
  const last = parts.length > 1 ? parts[parts.length - 1][0] : "";
  return (first + last).toUpperCase() || source[0]!.toUpperCase();
}

// Member user_id is numeric while the auth store user id can be typed/serialized
// as a string — compare as strings so the "(you)" marker and self-removal guard
// work regardless.
function isCurrentUser(userId: number): boolean {
  const me = authStore.user?.id;
  return me != null && String(userId) === String(me);
}

const isOwner = computed(() => canManageCollection(collection.value));
// Owners and editors curate the query list (add, unpin, move); members read
// and run. The server checks the direct or team-derived role, with no admin bypass.
const canCurate = computed(() => curatesCollection(collection.value?.caller_role));
// Owner authority over a link's query: its creator or a global admin. Only
// they create or convert a managed link.
function canManageItemLink(item: CollectionItem): boolean {
  return canManageLink(item.query, authStore.user);
}
function canRemoveItem(item: CollectionItem): boolean {
  return canRemoveLink(item, authStore.user, collection.value?.caller_role);
}
function canMoveItem(item: CollectionItem): boolean {
  return item.runnable && moveTargets.value.length > 0 && canRemoveItem(item);
}
const showsLinkKinds = computed(() => !!collection.value && !collection.value.is_personal);
// The creator converts from any role; a global admin needs no part in it.
function canConvertItem(item: CollectionItem): boolean {
  return showsLinkKinds.value && canManageItemLink(item) && (!!collection.value?.caller_role || isGlobalAdmin.value);
}
// Anyone who can run a query can schedule a report on it.
function canScheduleItem(item: CollectionItem): boolean {
  return item.runnable && !metaStore.demoReadOnly;
}
function scheduleReport(queryId: number) {
  void router.push({ name: "Reports", query: { saved_query: String(queryId) } });
}
function hasItemActions(item: CollectionItem): boolean {
  return canScheduleItem(item) || canMoveItem(item) || canConvertItem(item) || canRemoveItem(item);
}
// Global/team admins pick from the user directory; regular collection owners
// pick from teammates in their teams. Backend requires direct ownership.
const canInviteMembers = computed(() => canInviteToCollection(collection.value));
// Team shares are managed by actual collection owners only: the server rejects
// global admins who do not own the collection, so canManageCollection's admin
// bypass must not apply. Owners need no user directory to share with a team.
const canManageTeams = computed(
  () => collection.value?.caller_role === "owner" && !collection.value.is_personal
);

function translateCollectionRole(role: string) {
  switch (role) {
    case "owner": return t("library.roleOwner");
    case "editor": return t("library.roleEditor");
    case "member": return t("library.roleMember");
    default: return role;
  }
}

const showAddMember = ref(false);
const newMemberId = ref("");
const newMemberRole = ref<"owner" | "editor" | "member">("member");

// Users available for invite: candidates minus current members
const availableUserItems = computed<SearchableItem[]>(() => getAvailableUserItems(members.value));

const showAddTeam = ref(false);
const newTeamId = ref("");

// Global admins may share with any existing team; other owners only with teams
// they belong to (the server enforces the same rule).
const shareableTeams = computed(() => {
  const sharedIds = new Set(sharedTeams.value.map((t) => t.team_id));
  const candidates = isGlobalAdmin.value ? teamsStore.adminTeams : teamsStore.userTeams;
  return candidates.filter((t) => !sharedIds.has(t.id));
});
const shareableTeamItems = computed<SearchableItem[]>(() =>
  shareableTeams.value.map((t) => ({ value: String(t.id), label: t.name }))
);

const showRename = ref(false);
const renameName = ref("");
const renameDescription = ref("");

const showDeleteDialog = ref(false);

// Confirm-dialog state — populated by handleRemove* and consumed by the
// ConfirmDialog instances at the bottom of the template.
const pendingMemberRemoval = ref<number | null>(null);
const pendingTeamRemoval = ref<number | null>(null);
const pendingItemRemoval = ref<number | null>(null);

async function load() {
  if (!collectionID.value) return;
  if (!collection.value) {
    await store.fetchCollections();
  }
  const tasks: Promise<unknown>[] = [store.fetchItems(collectionID.value)];
  // Skip member fetch when the section won't render — personal collections
  // hide it, and only the collection owner (or a global admin) may view the
  // member roster.
  if (collection.value && !collection.value.is_personal && isOwner.value) {
    tasks.push(store.fetchMembers(collectionID.value), store.fetchTeams(collectionID.value));
  }
  await Promise.all(tasks);
}

onMounted(load);
watch(collectionID, load);
watch(
  [() => props.focusSection, () => collection.value?.id],
  ([section, id]) => {
    if (section === "members" && id) {
      void nextTick(() => scrollToSection("members"));
    }
  },
  { immediate: true },
);

// Load invite candidates only when the invite dialog opens.
watch(showAddMember, async (isOpen) => {
  if (!isOpen || !canInviteMembers.value) return;
  await loadCandidates();
});

// Reload candidates on every open: team membership can change in another
// session, and a cached list would hide new teams or offer revoked ones.
watch(showAddTeam, async (isOpen) => {
  if (!isOpen) return;
  if (isGlobalAdmin.value) {
    await teamsStore.loadAdminTeams(true);
  } else {
    await teamsStore.loadUserTeams();
  }
  if (!shareableTeamItems.value.some((item) => item.value === newTeamId.value)) {
    newTeamId.value = "";
  }
});

async function handleAddTeam() {
  const teamId = Number(newTeamId.value);
  if (!teamId) return;
  const result = await store.addTeam(collectionID.value, { team_id: teamId });
  if (result.success) {
    showAddTeam.value = false;
    newTeamId.value = "";
  }
}

async function confirmTeamRemoval() {
  const teamId = pendingTeamRemoval.value;
  pendingTeamRemoval.value = null;
  if (teamId == null) return;
  await store.removeTeam(collectionID.value, teamId);
}

async function handleAddMember() {
  const idNum = Number(newMemberId.value);
  if (!idNum) {
    toast({ title: t("library.invalidUserID"), variant: "destructive", duration: TOAST_DURATION.WARNING });
    return;
  }
  const result = await store.addMember(collectionID.value, { user_id: idNum, role: newMemberRole.value });
  if (result.success) {
    showAddMember.value = false;
    newMemberId.value = "";
    newMemberRole.value = "member";
  }
}

// Role changes need direct ownership on the server, so a global admin who
// does not own the collection sees roles read-only.
const canChangeRoles = computed(() => collection.value?.caller_role === "owner");
// The only owner cannot change their own role: the server rejects it, and the
// collection would be left with nobody to manage it.
const ownerCount = computed(() => members.value.filter((m) => m.role === "owner").length);
function isSoleOwner(m: CollectionMember): boolean {
  return m.role === "owner" && ownerCount.value <= 1;
}

// Demoting yourself from owner hides this pane's management controls, so it
// asks first. Every other role change saves straight away.
const pendingSelfDemotion = ref<CollectionRole | null>(null);

async function handleRoleChange(m: CollectionMember, role: CollectionRole) {
  if (role === m.role) return;
  if (isCurrentUser(m.user_id) && m.role === "owner") {
    pendingSelfDemotion.value = role;
    return;
  }
  await store.updateMemberRole(collectionID.value, m.user_id, role);
}

async function confirmSelfDemotion() {
  const role = pendingSelfDemotion.value;
  const me = members.value.find((m) => isCurrentUser(m.user_id));
  pendingSelfDemotion.value = null;
  if (!role || !me) return;
  await store.updateMemberRole(collectionID.value, me.user_id, role);
}

function handleRemoveMember(userId: number) {
  pendingMemberRemoval.value = userId;
}

async function confirmMemberRemoval() {
  const userId = pendingMemberRemoval.value;
  pendingMemberRemoval.value = null;
  if (userId == null) return;
  await store.removeMember(collectionID.value, userId);
}

function openRename() {
  if (!collection.value) return;
  renameName.value = collection.value.name;
  renameDescription.value = collection.value.description ?? "";
  showRename.value = true;
}

async function handleRename() {
  if (!renameName.value.trim()) return;
  const result = await store.updateCollection(collectionID.value, {
    name: renameName.value.trim(),
    description: renameDescription.value.trim(),
  });
  if (result.success) showRename.value = false;
}

function handleRemoveItem(queryId: number) {
  pendingItemRemoval.value = queryId;
}

async function confirmItemRemoval() {
  const queryId = pendingItemRemoval.value;
  pendingItemRemoval.value = null;
  if (queryId == null) return;
  await store.removeItem(collectionID.value, queryId);
}

// Switch a link between a pin and a managed link. The server refuses anyone
// without owner authority over the query.
async function handleConvertItem(item: CollectionItem) {
  const kind = item.kind === "managed" ? "pin" : "managed";
  await store.updateItem(collectionID.value, item.query.id, { kind });
}

function openQuery(queryId: number) {
  router.push(`/logs/saved/${queryId}`);
}

// --- Add an existing saved query to this collection (fix 4) ---
const showAddQuery = ref(false);

const pinnedIds = computed(() => new Set(items.value.map((i) => i.query.id)));
// Saved queries the caller can pin here, minus ones already in the collection.
const unpinnedQueries = computed(() =>
  (savedQueriesStore.queries ?? []).filter((sq) => !pinnedIds.value.has(sq.id))
);
const { search: addQuerySearch, rows: addableQueries, page: addQueryPage, pageRows: addQueryRows } = useTableSearchSort(unpinnedQueries, {
  searchKeys: ["name", (sq) => sq.source_name],
  resetPageOn: [showAddQuery],
});

watch(showAddQuery, async (isOpen) => {
  // Always fetch the unscoped list on open: the store may hold a source-scoped
  // result from the explorer, which would hide queries from other sources.
  if (isOpen) {
    await savedQueriesStore.list();
  }
});

// Creators and admins add a managed link to a shared collection by default,
// which delegates edit to its owners and editors. Everyone else adds a pin.
const editorsCanEdit = ref(true);
const showsAddToggle = computed(() =>
  !!collection.value && unpinnedQueries.value.some((sq) => showsLinkToggle(collection.value!, sq, authStore.user)),
);

async function handleAddQuery(sq: { id: number; created_by?: number | null }) {
  if (!collection.value) return;
  const kind = linkKindForAdd(collection.value, sq, authStore.user, editorsCanEdit.value);
  await store.addItem(collectionID.value, { saved_query_id: sq.id, kind });
}

// --- Move a query to a different collection (fix 1) ---
const pendingMoveQueryId = ref<number | null>(null);
const moveTargetId = ref("");
// Collections the caller can move into: any they own or edit, excluding the
// current one.
const moveTargets = computed(() =>
  store.collections.filter((c) => c.id !== collectionID.value && curatesCollection(c.caller_role))
);
const moveTargetItems = computed<SearchableItem[]>(() =>
  moveTargets.value.map((c) => ({ value: String(c.id), label: c.name }))
);

function openMove(queryId: number) {
  pendingMoveQueryId.value = queryId;
  moveTargetId.value = "";
}

async function handleMove() {
  const queryId = pendingMoveQueryId.value;
  const target = Number(moveTargetId.value);
  const item = items.value.find((i) => i.query.id === queryId);
  const targetCollection = moveTargets.value.find((c) => c.id === target);
  if (queryId == null || !target || !item || !targetCollection) return;
  // Move = link into the target with the source link's kind, then unlink from
  // the current collection. If the add fails we keep it where it is rather
  // than orphan it.
  const kind = linkKindForMove(item.kind, targetCollection);
  const added = await store.addItem(target, { saved_query_id: queryId, kind }, { notify: false });
  if (!added.success) return;
  await store.removeItem(collectionID.value, queryId, { notify: false });
  pendingMoveQueryId.value = null;
  toast({ title: t("library.queryMoved"), duration: TOAST_DURATION.SUCCESS });
}

async function handleDeleteCollection() {
  if (!collection.value) return;
  const id = collection.value.id;
  await store.deleteCollection(id);
  showDeleteDialog.value = false;
  emit("deleted", id);
}
</script>

<template>
  <div class="space-y-6">
    <EmptyState
      v-if="!collection && !store.isLoading"
      :title="t('library.collectionNotFound')"
      :description="t('library.collectionNotFoundDescription')"
    />

    <template v-else-if="collection">
      <PageHeader :title="collection.name" :description="collection.description || undefined">
        <template #actions>
          <Button v-if="isOwner && !collection.is_personal" variant="outline" size="sm" @click="openRename">
            <Pencil class="mr-2 h-4 w-4" />
            {{ t('library.rename') }}
          </Button>
          <Button v-if="isOwner && !collection.is_personal" variant="destructive" size="sm" @click="showDeleteDialog = true">
            <Trash2 class="mr-2 h-4 w-4" />
            {{ t('ui.delete') }}
          </Button>
        </template>
      </PageHeader>

      <!-- Metadata strip: visibility, caller's role, and at-a-glance counts. -->
      <div class="flex flex-wrap items-center gap-x-3 gap-y-1.5 text-sm text-muted-foreground">
        <Badge
          :variant="collection.is_personal ? 'secondary' : 'outline'"
          class="inline-flex items-center gap-1 font-medium"
        >
          <Lock v-if="collection.is_personal" class="h-3 w-3" />
          <Users v-else class="h-3 w-3" />
          {{ collection.is_personal ? t('library.personal') : t('library.shared') }}
        </Badge>
        <template v-if="collection.caller_role">
          <span class="text-muted-foreground/40">•</span>
          <span>
            {{ t('library.yourRole') }}
            <span class="font-medium text-foreground">{{ translateCollectionRole(collection.caller_role) }}</span>
          </span>
        </template>
        <span class="text-muted-foreground/40">•</span>
        <i18n-t keypath="collections.items" :plural="itemCount" scope="global">
          <template #count><span class="font-medium text-foreground tabular-nums">{{ itemCount }}</span></template>
        </i18n-t>
        <template v-if="!collection.is_personal && isOwner">
          <span class="text-muted-foreground/40">•</span>
          <button
            type="button"
            class="transition-colors hover:text-foreground hover:underline"
            @click="scrollToSection('members')"
          >
            <i18n-t keypath="collections.members" :plural="memberCount" scope="global">
              <template #count><span class="font-medium text-foreground tabular-nums">{{ memberCount }}</span></template>
            </i18n-t>
          </button>
          <span class="text-muted-foreground/40">•</span>
          <button
            type="button"
            class="transition-colors hover:text-foreground hover:underline"
            @click="scrollToSection('teams')"
          >
            <i18n-t keypath="library.teamCount" :plural="teamCount" scope="global">
              <template #count><span class="font-medium text-foreground tabular-nums">{{ teamCount }}</span></template>
            </i18n-t>
          </button>
        </template>
        <template v-if="collection.created_at">
          <span class="text-muted-foreground/40">•</span>
          <span>{{ t('library.createdOn', { date: formatDate(collection.created_at) }) }}</span>
        </template>
      </div>

      <Alert v-if="store.error" variant="destructive">
        <AlertCircle class="h-4 w-4" />
        <AlertDescription>{{ store.error.message }}</AlertDescription>
      </Alert>

      <PageSection
        :title="t('library.queries')"
        :description="t('library.pinnedQueriesDescription')"
        flush
      >
        <template v-if="canCurate" #actions>
          <Button variant="outline" size="sm" @click="showAddQuery = true">
            <Plus class="mr-2 h-4 w-4" />
            {{ t('library.addQuery') }}
          </Button>
        </template>
        <LoadingState v-if="store.isLoadingOperation(`listItems-${collectionID}`)" />
        <EmptyState
          v-else-if="items.length === 0"
          :icon="FileSearch"
          :title="t('library.noQueriesPinned')"
          :description="t('library.noQueriesPinnedDescription')"
        />
        <template v-else>
          <div class="border-b p-3">
            <SearchInput v-model="itemSearch" :placeholder="t('library.searchQueries')" />
          </div>
          <EmptyState
            v-if="sortedItems.length === 0"
            :icon="FileSearch"
            :title="t('library.noMatches')"
            :description="t('library.nothingMatches', { query: itemSearch })"
          />
          <Table v-else class="min-w-[640px]">
            <TableHeader>
              <TableRow>
                <TableHead class="w-[40px] px-4">{{ t('library.type') }}</TableHead>
                <TableHead class="px-4">
                  <SortHeader column="name" :sort-key="itemSortKey" :sort-dir="itemSortDir" @toggle="toggleItemSort">{{ t('ui.name') }}</SortHeader>
                </TableHead>
                <TableHead class="w-[150px] px-4">
                  <SortHeader column="source" :sort-key="itemSortKey" :sort-dir="itemSortDir" @toggle="toggleItemSort">{{ t('ui.source') }}</SortHeader>
                </TableHead>
                <TableHead class="w-[170px] px-4">
                  <SortHeader column="createdBy" :sort-key="itemSortKey" :sort-dir="itemSortDir" @toggle="toggleItemSort">{{ t('library.createdBy') }}</SortHeader>
                </TableHead>
                <TableHead class="w-[140px] px-4">
                  <SortHeader column="updated" :sort-key="itemSortKey" :sort-dir="itemSortDir" @toggle="toggleItemSort">{{ t('ui.updated2') }}</SortHeader>
                </TableHead>
                <TableHead class="w-[60px] px-4" />
              </TableRow>
            </TableHeader>
            <TableBody>
              <TableRow
                v-for="item in sortedItems"
                :key="item.query.id"
                :class="!item.runnable && 'opacity-60'"
              >
                <TableCell class="px-4 py-3">
                  <Lock
                    v-if="!item.runnable"
                    class="h-4 w-4 text-muted-foreground"
                    :title="t('library.noQuerySourceAccess')"
                  />
                  <Search
                    v-else-if="item.query.query_language === 'logchefql'"
                    class="h-4 w-4 text-muted-foreground"
                    title="LogchefQL"
                  />
                  <Database v-else class="h-4 w-4 text-muted-foreground" title="SQL" />
                </TableCell>
                <TableCell class="px-4 py-3 whitespace-normal">
                  <button
                    type="button"
                    class="font-medium text-foreground text-left hover:underline disabled:cursor-not-allowed disabled:hover:no-underline"
                    :class="!item.runnable && 'text-muted-foreground'"
                    :disabled="!item.runnable"
                    @click="openQuery(item.query.id)"
                  >
                    {{ item.query.name }}
                  </button>
                  <Badge
                    v-if="showsLinkKinds"
                    variant="outline"
                    class="ml-2 inline-flex items-center gap-1 align-middle font-normal"
                    :title="item.kind === 'managed' ? t('library.linkManagedHint') : t('library.linkPinHint')"
                    :data-link-kind="item.kind"
                  >
                    <ShieldCheck v-if="item.kind === 'managed'" class="h-3 w-3" />
                    <Pin v-else class="h-3 w-3" />
                    {{ item.kind === 'managed' ? t('library.linkManaged') : t('library.linkPin') }}
                  </Badge>
                  <p v-if="item.query.description" class="text-xs text-muted-foreground mt-0.5 truncate max-w-[400px]">
                    {{ item.query.description }}
                  </p>
                </TableCell>
                <TableCell class="px-4 py-3 text-muted-foreground text-xs">
                  <span class="inline-block max-w-[130px] truncate align-bottom">
                    {{ item.query.source_name || `source ${item.query.source_id}` }}
                  </span>
                </TableCell>
                <TableCell class="px-4 py-3 text-muted-foreground text-xs">
                  <span
                    v-if="item.query.created_by_name || item.query.created_by_email"
                    class="inline-block max-w-[150px] truncate align-bottom"
                    :title="item.query.created_by_email"
                  >
                    {{ item.query.created_by_name || item.query.created_by_email }}
                  </span>
                  <span v-else class="text-muted-foreground/50">{{ t('common.unknown') }}</span>
                </TableCell>
                <TableCell class="px-4 py-3 text-muted-foreground text-xs tabular-nums">
                  {{ formatDate(item.query.updated_at) }}
                </TableCell>
                <TableCell class="px-4 py-3 text-right">
                  <RowActionsMenu
                    v-if="hasItemActions(item)"
                    :delete-label="t('library.remove')"
                    :on-delete="canRemoveItem(item) ? () => handleRemoveItem(item.query.id) : undefined"
                  >
                    <template v-if="canScheduleItem(item) || canMoveItem(item) || canConvertItem(item)" #default>
                      <DropdownMenuItem v-if="canScheduleItem(item)" @click="scheduleReport(item.query.id)">
                        <CalendarClock class="mr-2 h-4 w-4" />
                        {{ t('reports.scheduleReport') }}
                      </DropdownMenuItem>
                      <DropdownMenuItem v-if="canMoveItem(item)" @click="openMove(item.query.id)">
                        <FolderInput class="mr-2 h-4 w-4" />
                        {{ t('library.move') }}
                      </DropdownMenuItem>
                      <DropdownMenuItem v-if="canConvertItem(item)" @click="handleConvertItem(item)">
                        <Pin v-if="item.kind === 'managed'" class="mr-2 h-4 w-4" />
                        <ShieldCheck v-else class="mr-2 h-4 w-4" />
                        {{ item.kind === 'managed' ? t('library.revokeDelegation') : t('library.delegateEdit') }}
                      </DropdownMenuItem>
                    </template>
                  </RowActionsMenu>
                </TableCell>
              </TableRow>
            </TableBody>
          </Table>
        </template>
      </PageSection>

      <div v-if="!collection.is_personal && isOwner" id="members" ref="membersSectionEl">
        <PageSection
          :title="t('library.members')"
          :description="t('library.collectionMembersDescription')"
          flush
        >
          <template v-if="canInviteMembers" #actions>
            <Button variant="outline" size="sm" @click="showAddMember = true">
              <UserPlus class="mr-2 h-4 w-4" />
              {{ t('library.inviteMember') }}
            </Button>
          </template>
          <LoadingState v-if="store.isLoadingOperation(`listMembers-${collectionID}`)" />
          <ul v-else class="divide-y">
            <li v-for="m in members" :key="m.user_id" class="flex items-center gap-3 px-4 py-3">
              <div
                class="flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-muted text-xs font-medium text-muted-foreground"
                aria-hidden="true"
              >
                {{ memberInitials(m) }}
              </div>
              <div class="min-w-0 flex-1">
                <p class="truncate text-sm font-medium">
                  {{ m.full_name || m.email || t('pages.userNumber', { id: m.user_id }) }}
                  <span v-if="isCurrentUser(m.user_id)" class="ml-1 text-xs font-normal text-muted-foreground">({{ t('library.you') }})</span>
                </p>
                <p class="truncate text-xs text-muted-foreground">{{ m.email }}</p>
              </div>
              <Select
                v-if="canChangeRoles"
                :model-value="m.role"
                :disabled="isSoleOwner(m)"
                @update:model-value="(role) => handleRoleChange(m, role as CollectionRole)"
              >
                <SelectTrigger
                  class="h-8 w-28 shrink-0"
                  :aria-label="t('library.memberRoleFor', { name: m.full_name || m.email || m.user_id })"
                  :title="isSoleOwner(m) ? t('library.soleOwnerRoleLocked') : undefined"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="owner">{{ t('library.roleOwner') }}</SelectItem>
                  <SelectItem value="editor">{{ t('library.roleEditor') }}</SelectItem>
                  <SelectItem value="member">{{ t('library.roleMember') }}</SelectItem>
                </SelectContent>
              </Select>
              <Badge
                v-else
                :variant="m.role === 'owner' ? 'secondary' : 'outline'"
                class="w-16 shrink-0 justify-center capitalize"
              >
                {{ translateCollectionRole(m.role) }}
              </Badge>
              <div class="flex w-8 shrink-0 justify-center">
                <Button
                  v-if="collection.caller_role === 'owner' && !isCurrentUser(m.user_id)"
                  variant="ghost"
                  size="icon"
                  class="h-8 w-8 text-muted-foreground hover:text-destructive"
                  :title="t('library.removeMember')"
                  @click="handleRemoveMember(m.user_id)"
                >
                  <X class="h-4 w-4" />
                </Button>
              </div>
            </li>
          </ul>
        </PageSection>
      </div>

      <div v-if="!collection.is_personal && isOwner" id="teams" ref="teamsSectionEl">
        <PageSection
          :title="t('library.sharedTeams')"
          :description="t('library.sharedTeamsDescription')"
          flush
        >
          <template v-if="canManageTeams" #actions>
            <Button variant="outline" size="sm" @click="showAddTeam = true">
              <Users class="mr-2 h-4 w-4" />
              {{ t('library.shareWithTeam') }}
            </Button>
          </template>
          <LoadingState v-if="store.isLoadingOperation(`listTeams-${collectionID}`)" />
          <EmptyState
            v-else-if="sharedTeams.length === 0"
            class="py-6"
            :icon="Users"
            :description="t('library.noSharedTeams')"
          />
          <ul v-else class="divide-y">
            <li v-for="team in sharedTeams" :key="team.team_id" class="flex items-center gap-3 px-4 py-3">
              <div
                class="flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-muted text-muted-foreground"
                aria-hidden="true"
              >
                <Users class="h-4 w-4" />
              </div>
              <p class="min-w-0 flex-1 truncate text-sm font-medium">{{ team.team_name }}</p>
              <Badge variant="outline" class="w-16 shrink-0 justify-center capitalize">
                {{ translateCollectionRole('member') }}
              </Badge>
              <div class="flex w-8 shrink-0 justify-center">
                <Button
                  v-if="canManageTeams"
                  variant="ghost"
                  size="icon"
                  class="h-8 w-8 text-muted-foreground hover:text-destructive"
                  :title="t('library.removeTeamShare')"
                  @click="pendingTeamRemoval = team.team_id"
                >
                  <X class="h-4 w-4" />
                </Button>
              </div>
            </li>
          </ul>
        </PageSection>
      </div>
    </template>

    <Dialog :open="showAddTeam" @update:open="(val) => !val && (showAddTeam = false)">
      <DialogContent class="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{{ t('library.shareWithTeam') }}</DialogTitle>
          <DialogDescription>
            {{ t('library.shareWithTeamDescription') }}
          </DialogDescription>
        </DialogHeader>
        <form @submit.prevent="handleAddTeam" class="space-y-4">
          <div class="grid gap-2">
            <Label>{{ t('library.team') }}</Label>
            <SearchableSelect
              v-model="newTeamId"
              :items="shareableTeamItems"
              :placeholder="t('library.selectTeamToShare')"
              :search-placeholder="t('library.searchTeams')"
              :empty-text="t('library.noTeamsAvailable')" />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" @click="showAddTeam = false">{{ t('ui.cancel') }}</Button>
            <Button type="submit" :disabled="!newTeamId">{{ t('library.share') }}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>

    <Dialog :open="showAddMember" @update:open="(val) => !val && (showAddMember = false)">
      <DialogContent class="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{{ t('library.inviteMember') }}</DialogTitle>
          <DialogDescription>
            {{ t('library.inviteMemberDescription') }}
          </DialogDescription>
        </DialogHeader>
        <form @submit.prevent="handleAddMember" class="space-y-4">
          <div class="grid gap-2">
            <Label>{{ t('access.user') }}</Label>
            <SearchableSelect
              v-model="newMemberId"
              :items="availableUserItems"
              :placeholder="t('library.selectUserToInvite')"
              :search-placeholder="t('access.searchUsers')"
              :empty-text="t('access.noUsersAvailable')" />
            <p v-if="!canListAllUsers" class="text-xs text-muted-foreground">
              {{ t('library.inviteTeammatesHint') }}
            </p>
          </div>
          <div class="grid gap-2">
            <Label>{{ t('ui.role') }}</Label>
            <Select v-model="newMemberRole">
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="member">{{ t('library.memberRoleDescription') }}</SelectItem>
                <SelectItem value="editor">{{ t('library.editorRoleDescription') }}</SelectItem>
                <SelectItem value="owner">{{ t('library.ownerRoleDescription') }}</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" @click="showAddMember = false">{{ t('ui.cancel') }}</Button>
            <Button type="submit" :disabled="!newMemberId">{{ t('library.invite') }}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>

    <Dialog :open="showRename" @update:open="(val) => !val && (showRename = false)">
      <DialogContent class="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{{ t('library.renameCollection') }}</DialogTitle>
        </DialogHeader>
        <form @submit.prevent="handleRename" class="space-y-4">
          <div class="grid gap-2">
            <Label for="rename-name">{{ t('ui.name') }}</Label>
            <Input id="rename-name" v-model="renameName" required />
          </div>
          <div class="grid gap-2">
            <Label for="rename-description">{{ t('library.optionalDescription') }}</Label>
            <Textarea id="rename-description" v-model="renameDescription" rows="3" />
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" @click="showRename = false">{{ t('ui.cancel') }}</Button>
            <Button type="submit" :disabled="!renameName.trim()">{{ t('ui.save') }}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>

    <!-- Add an existing saved query to this collection (fix 4) -->
    <Dialog :open="showAddQuery" @update:open="(val) => !val && (showAddQuery = false)">
      <DialogContent class="sm:max-w-lg max-h-[calc(100dvh-2rem)] flex flex-col gap-0 p-0 overflow-hidden">
        <DialogHeader class="shrink-0 border-b px-6 pt-5 pb-3.5 pr-12 text-left">
          <DialogTitle>{{ t('library.addQuery') }}</DialogTitle>
          <DialogDescription>
            {{ t('library.addQueryDescription') }}
          </DialogDescription>
        </DialogHeader>
        <div class="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-6 py-4">
          <SearchInput v-model="addQuerySearch" :placeholder="t('library.searchQueries')" class="max-w-none shrink-0" />
          <div v-if="showsAddToggle" class="flex items-start gap-2.5 rounded-md border bg-muted/25 px-3 py-2.5 shrink-0">
            <Checkbox id="add_editors_can_edit" class="mt-0.5" :model-value="editorsCanEdit" @update:model-value="(value) => (editorsCanEdit = value === true)" />
            <div class="space-y-0.5 leading-snug">
              <Label for="add_editors_can_edit" class="cursor-pointer text-sm font-medium">{{ t('library.editorsCanEdit') }}</Label>
              <p class="text-xs text-muted-foreground">{{ t('library.editorsCanEditDescription') }} {{ t('library.editorsCanEditAddHint') }}</p>
            </div>
          </div>
          <LoadingState v-if="savedQueriesStore.isLoading" />
          <EmptyState
            v-else-if="addableQueries.length === 0"
            class="py-6"
            :description="addQuerySearch ? t('library.noQueriesMatch') : t('library.noQueriesAvailable')"
          />
          <ul v-else class="min-h-0 max-h-72 overflow-y-auto divide-y rounded-md border">
            <li v-for="sq in addQueryRows" :key="sq.id" class="flex items-center gap-3 px-3 py-2">
              <div class="min-w-0 flex-1">
                <p class="truncate text-sm font-medium">{{ sq.name }}</p>
                <p class="truncate text-xs text-muted-foreground">
                  {{ sq.source_name || `source ${sq.source_id}` }}
                </p>
              </div>
              <Button size="sm" variant="outline" @click="handleAddQuery(sq)">{{ t('ui.add') }}</Button>
            </li>
          </ul>
          <ListPager v-if="!savedQueriesStore.isLoading" v-model:page="addQueryPage" :total="addableQueries.length" />
        </div>
        <DialogFooter class="shrink-0 border-t px-6 py-3.5">
          <Button type="button" variant="outline" @click="showAddQuery = false">{{ t('library.done') }}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>

    <!-- Move a query to a different collection (fix 1) -->
    <Dialog :open="pendingMoveQueryId !== null" @update:open="(val) => !val && (pendingMoveQueryId = null)">
      <DialogContent class="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{{ t('library.moveToCollection') }}</DialogTitle>
          <DialogDescription>
            {{ t('library.moveQueryDescription') }}
          </DialogDescription>
        </DialogHeader>
        <div class="grid gap-2">
          <Label>{{ t('library.destinationCollection') }}</Label>
          <SearchableSelect
            v-model="moveTargetId"
            :items="moveTargetItems"
            :placeholder="t('library.selectCollection')"
            :search-placeholder="t('library.searchCollections')"
            :empty-text="t('library.noCollectionsAvailable')" />
        </div>
        <DialogFooter>
          <Button type="button" variant="outline" @click="pendingMoveQueryId = null">{{ t('ui.cancel') }}</Button>
          <Button type="button" :disabled="!moveTargetId" @click="handleMove">{{ t('library.move') }}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>

    <ConfirmDialog
      :open="pendingMemberRemoval !== null"
      :title="t('library.removeMemberTitle')"
      :description="t('library.removeMemberDescription')"
      :confirm-text="t('library.remove')"
      destructive
      @update:open="(v) => { if (!v) pendingMemberRemoval = null }"
      @confirm="confirmMemberRemoval"
    />
    <ConfirmDialog
      :open="pendingSelfDemotion !== null"
      :title="t('library.demoteSelfTitle')"
      :description="t('library.demoteSelfDescription')"
      :confirm-text="t('library.demoteSelfConfirm')"
      destructive
      @update:open="(v) => { if (!v) pendingSelfDemotion = null }"
      @confirm="confirmSelfDemotion"
    />
    <ConfirmDialog
      :open="pendingTeamRemoval !== null"
      :title="t('library.removeTeamShareTitle')"
      :description="t('library.removeTeamShareDescription')"
      :confirm-text="t('library.remove')"
      destructive
      @update:open="(v) => { if (!v) pendingTeamRemoval = null }"
      @confirm="confirmTeamRemoval"
    />
    <ConfirmDialog
      :open="pendingItemRemoval !== null"
      :title="t('library.removeQueryTitle')"
      :description="t('library.removeQueryDescription')"
      :confirm-text="t('library.remove')"
      destructive
      @update:open="(v) => { if (!v) pendingItemRemoval = null }"
      @confirm="confirmItemRemoval"
    />

    <ConfirmDialog
      v-model:open="showDeleteDialog"
      :title="t('library.deleteCollectionTitle', { name: collection?.name ?? '' })"
      :description="t('library.deleteCollectionDescription')"
      :confirm-text="t('ui.delete')"
      destructive
      @confirm="handleDeleteCollection"
    />
  </div>
</template>
