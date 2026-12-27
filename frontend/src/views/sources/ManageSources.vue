<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { onMounted, ref } from 'vue'
import { Button } from '@/components/ui/button'
import ErrorAlert from '@/components/ui/ErrorAlert.vue'
import ConfirmDialog from '@/components/ui/ConfirmDialog.vue'
import { PageHeader, EmptyState, LoadingState, SortHeader, SearchInput, RowActionsMenu } from '@/components/layout'
import { Plus, Pencil, Database, Search } from 'lucide-vue-next'
import { useRouter } from 'vue-router'
import { type Source, type VictoriaLogsConnectionInfo, asClickHouseConnection } from '@/api/sources'
import {
    Table,
    TableBody,
    TableCell,
    TableHead,
    TableHeader,
    TableRow,
} from '@/components/ui/table'
import { Badge } from '@/components/ui/badge'
import { getErrorMessage } from '@/api/types'
import { useSourcesStore } from '@/stores/sources'
import { useTableSearchSort } from '@/composables/useTableSearchSort'
import { getSourceTypeLabel } from '@/lib/queryMetadata'
import { formatDate, getSourceConnectionDetails } from '@/utils/format'

const router = useRouter()
const { t } = useI18n()
// This route is only accessible by admins
const sourcesStore = useSourcesStore()

const loadError = ref<string | null>(null)

// Build a searchable string from a source's connection, handling both
// ClickHouse (database.table @ host) and VictoriaLogs (base_url) shapes.
const connectionSearchText = (s: Source): string => {
    const ch = asClickHouseConnection(s.connection)
    if (ch) return `${ch.database}.${ch.table_name} ${ch.host}`
    const vl = s.connection as VictoriaLogsConnectionInfo
    return vl?.base_url ?? ''
}
const showDeleteDialog = ref(false)
const sourceToDelete = ref<Source | null>(null)

function translateConnectionLabel(label: string) {
    switch (label) {
        case 'Host': return t('sources.connectionHost')
        case 'Database': return t('sources.database')
        case 'Table': return t('sources.tableName')
        case 'Base URL': return t('sources.baseURL')
        case 'Tenant': return t('sources.tenantScope')
        case 'Scope': return t('sources.immutableScopeQuery')
        default: return label
    }
}

// Client-side search + sort over the fully-loaded sources list.
const {
    search: sourceSearch,
    rows: sortedSources,
    sortKey: sourceSortKey,
    sortDir: sourceSortDir,
    toggleSort: toggleSourceSort,
} = useTableSearchSort(() => sourcesStore.sources, {
    searchKeys: [
        'name',
        (s) => s.description,
        (s) => connectionSearchText(s),
    ],
    sortAccessors: {
        name: (s) => (s.name || '').toLowerCase(),
        status: (s) => (s.is_connected ? 1 : 0),
        created: (s) => new Date(s.created_at),
    },
    initialSort: { key: 'name', dir: 'asc' },
    persistKey: 'sources',
})

const handleDelete = (source: Source) => {
    sourceToDelete.value = source
    showDeleteDialog.value = true
}

const handleDuplicate = (source: Source) => {
    router.push({ name: 'NewSource', query: { duplicateFrom: source.id } })
}

const handleEdit = (source: Source) => {
    router.push({ name: 'EditSource', params: { sourceId: source.id } })
}

// Load sources for admin view
const loadSources = async () => {
    // Since this is an admin-only route, directly use the admin function
    const result = await sourcesStore.loadAllSourcesForAdmin()
    loadError.value = result.success ? null : getErrorMessage(result.error)
}

const confirmDelete = async () => {
    if (!sourceToDelete.value) return

    await sourcesStore.deleteSource(sourceToDelete.value.id)

    // Reset UI state - store handles success/error
    showDeleteDialog.value = false
    sourceToDelete.value = null
}

onMounted(async () => {
    // Load admin sources
    await loadSources()
})
</script>

<template>
    <div class="space-y-6">
        <PageHeader :title="t('ui.sources')" :description="t('sources.manageDescription')">
            <template #actions>
                <Button size="sm" @click="router.push({ name: 'NewSource' })">
                    <Plus class="mr-2 h-4 w-4" />
                    {{ t('sources.addSource') }}
                </Button>
            </template>
        </PageHeader>

        <LoadingState
            v-if="sourcesStore.isLoadingOperation('loadAllSourcesForAdmin')"
            :label="t('sources.loadingSources')"
        />
        <ErrorAlert v-else-if="loadError && sourcesStore.sources.length === 0" :error="loadError"
            :title="t('sources.loadingSourcesFailed')" :retry-label="t('ui.retry')" @retry="loadSources" />
        <EmptyState
            v-else-if="sourcesStore.sources.length === 0"
            :icon="Database"
            :title="t('sources.noSourcesConfigured')"
            :description="t('sources.noSourcesDescription')"
        >
            <template #action>
                <Button size="sm" @click="router.push({ name: 'NewSource' })">
                    <Plus class="mr-2 h-4 w-4" />
                    {{ t('sources.addSource') }}
                </Button>
            </template>
        </EmptyState>
        <div v-else class="space-y-4">
                    <SearchInput v-model="sourceSearch" :placeholder="t('sources.searchSources')" />
                    <EmptyState
                        v-if="sortedSources.length === 0"
                        :icon="Search"
                        :title="t('access.noResults')"
                        :description="t('sources.noSourcesMatch')"
                        class="rounded-md border"
                    />
                    <div v-else class="rounded-md border">
                    <Table>
                        <TableHeader>
                            <TableRow>
                                <TableHead class="w-[220px]">
                                    <SortHeader column="name" :sort-key="sourceSortKey" :sort-dir="sourceSortDir" @toggle="toggleSourceSort">
                                        {{ t('sources.source') }}
                                    </SortHeader>
                                </TableHead>
                                <TableHead class="w-[120px]">{{ t('sources.type') }}</TableHead>
                                <TableHead class="w-[150px]">{{ t('sources.autoCreated') }}</TableHead>
                                <TableHead class="w-[150px]">{{ t('sources.timestampField') }}</TableHead>
                                <TableHead class="w-[300px]">{{ t('sources.connection') }}</TableHead>
                                <TableHead class="w-[100px]">
                                    <SortHeader column="status" :sort-key="sourceSortKey" :sort-dir="sourceSortDir" @toggle="toggleSourceSort">
                                        {{ t('sources.status') }}
                                    </SortHeader>
                                </TableHead>
                                <TableHead class="w-[100px]">
                                    <SortHeader column="created" :sort-key="sourceSortKey" :sort-dir="sourceSortDir" @toggle="toggleSourceSort">
                                        {{ t('sources.createdAt') }}
                                    </SortHeader>
                                </TableHead>
                                <TableHead class="w-[120px] text-right">{{ t('ui.actions') }}</TableHead>
                            </TableRow>
                        </TableHeader>
                        <TableBody>
                            <TableRow v-for="source in sortedSources" :key="source.id">
                                <TableCell class="max-w-[280px] whitespace-normal font-medium">
                                    <a @click="router.push({ name: 'SourceInspection', query: { sourceId: source.id } })"
                                        class="hover:underline cursor-pointer">
                                        {{ source.name }}
                                    </a>
                                    <div v-if="source.description" class="text-sm text-muted-foreground">
                                        {{ source.description }}
                                    </div>
                                </TableCell>
                                <TableCell>
                                    <Badge variant="outline">{{ getSourceTypeLabel(source) }}</Badge>
                                </TableCell>
                                <TableCell>
                                    <Badge :variant="source._meta_is_auto_created ? 'default' : 'secondary'"
                                        class="whitespace-nowrap">
                                        {{ source._meta_is_auto_created ? t('sources.yes') : t('sources.no') }}
                                    </Badge>
                                </TableCell>
                                <TableCell>
                                    <code
                                        class="font-mono text-xs bg-muted px-2 py-1 rounded">{{ source._meta_ts_field }}</code>
                                </TableCell>
                                <TableCell>
                                    <div class="text-sm space-y-1">
                                        <div
                                            v-for="detail in getSourceConnectionDetails(source)"
                                            :key="`${source.id}-${detail.label}`"
                                            class="flex items-start space-x-2"
                                        >
                                            <span class="text-muted-foreground">{{ translateConnectionLabel(detail.label) }}</span>
                                            <span :class="detail.monospace ? 'font-mono text-xs break-all' : 'font-medium break-all'">
                                                {{ detail.value }}
                                            </span>
                                        </div>
                                    </div>
                                </TableCell>
                                <TableCell>
                                    <Badge :variant="source.is_connected ? 'success' : 'destructive'"
                                        class="whitespace-nowrap">
                                        {{ source.is_connected ? t('sources.connected') : t('sources.disconnected') }}
                                    </Badge>
                                </TableCell>
                                <TableCell>{{ formatDate(source.created_at) }}</TableCell>
                                <TableCell class="text-right">
                                    <div class="flex items-center justify-end gap-1">
                                        <Button variant="ghost" size="icon" class="h-8 w-8" @click="handleEdit(source)"
                                                :title="t('sources.editSource')">
                                            <Pencil class="h-4 w-4" />
                                        </Button>
                                        <RowActionsMenu
                                            :delete-label="t('sources.deleteSource')"
                                            @duplicate="handleDuplicate(source)"
                                            @delete="handleDelete(source)"
                                        />
                                    </div>
                                </TableCell>
                            </TableRow>
                        </TableBody>
                    </Table>
                    </div>
        </div>

        <ConfirmDialog
            :open="showDeleteDialog"
            :title="t('sources.deleteSourceTitle')"
            :description="sourceToDelete ? t('sources.deleteSourceConfirmation', { name: sourceToDelete.name }) : undefined"
            :confirm-text="t('ui.delete')"
            destructive
            @update:open="(v) => { if (!v) { showDeleteDialog = false; sourceToDelete = null } }"
            @confirm="confirmDelete"
        />
    </div>
</template>
