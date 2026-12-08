<template>
    <Dialog v-model:open="showDialog">
        <DialogTrigger as-child>
            <slot>
                <Button>
                    <Plus class="mr-2 h-4 w-4" />
                    {{ t('access.addUser') }}
                </Button>
            </slot>
        </DialogTrigger>
        <DialogContent class="sm:max-w-[425px]">
            <DialogHeader>
                <DialogTitle>{{ t('access.addNewUser') }}</DialogTitle>
                <DialogDescription>
                    {{ t('access.createUserDescription') }}
                </DialogDescription>
            </DialogHeader>
            <form @submit.prevent="handleSubmit">
                <div class="grid gap-4 py-4">
                    <div class="grid grid-cols-4 items-center gap-4">
                        <Label for="full_name" class="text-right">{{ t('ui.fullName') }}</Label>
                        <Input id="full_name" v-model="formData.full_name" :placeholder="t('access.enterFullName')"
                            class="col-span-3" required :disabled="busy" />
                    </div>
                    <div class="grid grid-cols-4 items-center gap-4">
                        <Label for="email" class="text-right">{{ t('ui.email') }}</Label>
                        <Input id="email" v-model="formData.email" type="email" :placeholder="t('access.enterEmail')"
                            class="col-span-3" required :disabled="busy" />
                    </div>
                    <div class="grid grid-cols-4 items-center gap-4">
                        <Label for="role" class="text-right">{{ t('ui.role') }}</Label>
                        <div class="col-span-3">
                            <Select v-model="formData.role" :disabled="busy">
                                <SelectTrigger>
                                    <SelectValue :placeholder="t('access.selectRole')" />
                                </SelectTrigger>
                                <SelectContent>
                                    <SelectItem value="admin">{{ t('access.roleAdmin') }}</SelectItem>
                                    <SelectItem value="member">{{ t('access.roleMember') }}</SelectItem>
                                </SelectContent>
                            </Select>
                        </div>
                    </div>
                    <div class="grid grid-cols-4 items-center gap-4">
                        <Label for="status" class="text-right">{{ t('ui.status') }}</Label>
                        <div class="col-span-3">
                            <Select v-model="formData.status" :disabled="busy">
                                <SelectTrigger>
                                    <SelectValue :placeholder="t('access.selectStatus')" />
                                </SelectTrigger>
                                <SelectContent>
                                    <SelectItem value="active">{{ t('access.statusActive') }}</SelectItem>
                                    <SelectItem value="inactive">{{ t('access.statusInactive') }}</SelectItem>
                                </SelectContent>
                            </Select>
                        </div>
                    </div>
                    <template v-if="metaStore.localAuthEnabled">
                        <div class="grid grid-cols-4 items-center gap-4">
                            <Label for="password" class="text-right">{{ t('access.password') }}</Label>
                            <Input id="password" v-model="password" type="password" autocomplete="new-password"
                                class="col-span-3" :disabled="busy" data-testid="add-user-password" />
                        </div>
                        <div class="grid grid-cols-4 items-center gap-4">
                            <Label for="password_confirm" class="text-right">{{ t('access.confirmPassword') }}</Label>
                            <Input id="password_confirm" v-model="passwordConfirmation" type="password"
                                autocomplete="new-password" class="col-span-3" :disabled="busy"
                                data-testid="add-user-password-confirm" />
                        </div>
                        <div class="grid grid-cols-4 gap-4">
                            <div class="col-span-3 col-start-2 space-y-1">
                                <p class="text-sm text-muted-foreground">{{ t('access.passwordOptionalHint') }}</p>
                                <PasswordProblem v-if="passwordTouched" :problem="passwordProblem" />
                            </div>
                        </div>
                    </template>
                </div>
                <DialogFooter>
                    <Button type="submit" :disabled="busy">
                        {{ busy ? t('access.creating') : t('access.createUser') }}
                    </Button>
                </DialogFooter>
            </form>
        </DialogContent>
    </Dialog>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { ref, computed, watch } from 'vue'
import { storeToRefs } from 'pinia'
import { Button } from '@/components/ui/button'
import {
    Dialog,
    DialogContent,
    DialogDescription,
    DialogFooter,
    DialogHeader,
    DialogTitle,
    DialogTrigger,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Plus } from 'lucide-vue-next'
import {
    Select,
    SelectContent,
    SelectItem,
    SelectTrigger,
    SelectValue,
} from '@/components/ui/select'
import { usersApi, type CreateUserRequest } from '@/api/users'
import { useApiQuery } from '@/composables/useApiQuery'
import { useUsersStore } from '@/stores/users'
import { useMetaStore } from '@/stores/meta'
import PasswordProblem from '@/components/auth/PasswordProblem.vue'
import { localPasswordProblem } from '@/lib/localPassword'


const usersStore = useUsersStore()
const metaStore = useMetaStore()
const { t } = useI18n()
const showDialog = ref(false)

interface FormData extends CreateUserRequest {
    status: 'active' | 'inactive'
}

const formData = ref<FormData>({
    email: '',
    full_name: '',
    role: 'member',
    status: 'active',
})

// The password is optional. Without one the user signs in with single sign-on.
const password = ref('')
const passwordConfirmation = ref('')
const passwordTouched = ref(false)
const creatingWithPassword = ref(false)

const { isLoading } = storeToRefs(usersStore)
const busy = computed(() => isLoading.value || creatingWithPassword.value)
const { execute } = useApiQuery<unknown>()

// A typed password must not outlive the dialog or its submission: closing
// the dialog for any reason, or any finished create, clears it.
function clearPasswords() {
    password.value = ''
    passwordConfirmation.value = ''
    passwordTouched.value = false
}

watch(showDialog, (open) => {
    if (!open) clearPasswords()
})

const passwordProblem = computed(() =>
    password.value || passwordConfirmation.value
        ? localPasswordProblem(password.value, passwordConfirmation.value)
        : null,
)

const isFormValid = computed(() => {
    return formData.value.email && formData.value.full_name
})

// A create with a password calls the API directly, so the password is never
// a Pinia action argument that devtools would record.
async function createWithPassword(request: CreateUserRequest) {
    creatingWithPassword.value = true
    try {
        const result = await execute(() => usersApi.createUser(request), { successMessage: t('access.userCreated') })
        if (result.success) {
            await usersStore.loadUsers(true)
        }
        return result
    } finally {
        creatingWithPassword.value = false
    }
}

async function handleSubmit() {
    if (!isFormValid.value) return
    passwordTouched.value = true
    if (passwordProblem.value) return

    const request: CreateUserRequest = {
        email: formData.value.email,
        full_name: formData.value.full_name,
        role: formData.value.role,
        status: formData.value.status,
    }
    const withPassword = metaStore.localAuthEnabled && password.value !== ''
    let result: { success: boolean }
    try {
        result = withPassword
            ? await createWithPassword({ ...request, password: password.value })
            : await usersStore.createUser(request)
    } finally {
        clearPasswords()
    }

    if (result.success) {
        formData.value = {
            email: '',
            full_name: '',
            role: 'member',
            status: 'active',
        }
        showDialog.value = false
    }
}
</script>
