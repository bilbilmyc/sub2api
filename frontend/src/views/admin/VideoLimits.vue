<template>
  <BaseDialog
    :show="true"
    :title="v('limitTitle')"
    :close-on-escape="!saving"
    :show-close-button="!saving"
    @close="$emit('close')"
  >
    <p class="text-sm leading-6 text-gray-500 dark:text-gray-400">{{ v('queueNote') }}</p>
    <div class="mt-5 grid grid-cols-3 gap-2">
      <button
        v-for="s in defaults"
        :key="s"
        type="button"
        class="rounded-xl border p-3 text-left"
        :class="
          scope === s
            ? 'border-primary-500 bg-primary-50 dark:bg-primary-900/20'
            : 'border-gray-200 dark:border-dark-600'
        "
        @click="choose(s, 0)"
      >
        <span class="block text-xs text-gray-500 dark:text-gray-400">{{ v(s) }}</span>
        <span class="mt-1 block font-mono text-xl font-semibold">{{ limits[s] }}</span>
      </button>
    </div>
    <form class="my-5 space-y-3" @submit.prevent="save(false)">
      <div class="grid grid-cols-2 gap-3">
        <label class="text-sm"
          >{{ v('scope') }}
          <select
            class="input mt-1"
            :value="scope"
            @change="choose(($event.target as HTMLSelectElement).value as Scope, 0)"
          >
            <option v-for="s in scopes" :key="s" :value="s">{{ v(s) }}</option>
          </select>
        </label>
        <label class="text-sm"
          >{{ v('count') }}
          <select v-model.number="count" class="input mt-1">
            <option v-for="n in 32" :key="n" :value="n">{{ n }}</option>
          </select>
        </label>
      </div>
      <select
        v-if="scope === 'groups'"
        class="input"
        :value="id"
        :aria-label="v('groups')"
        @change="choose('groups', Number(($event.target as HTMLSelectElement).value))"
      >
        <option :value="0">{{ v('selectGroup') }}</option>
        <option v-for="g in groups" :key="g.id" :value="g.id">{{ g.name }} · #{{ g.id }}</option>
        <option v-if="id && !groups.some((g) => g.id === id)" :value="id">#{{ id }}</option>
      </select>
      <input
        v-if="scope === 'keys'"
        type="number"
        inputmode="numeric"
        min="1"
        step="1"
        class="input"
        :aria-label="v('keyPlaceholder')"
        :value="id || ''"
        :placeholder="v('keyPlaceholder')"
        @input="choose('keys', Number(($event.target as HTMLInputElement).value))"
      />
      <div class="flex justify-end gap-2">
        <button
          v-if="overridden"
          type="button"
          class="btn btn-secondary btn-sm"
          :disabled="saving"
          @click="save(true)"
        >
          {{ v('restore') }}
        </button>
        <button type="submit" class="btn btn-primary btn-sm" :disabled="!valid || saving">
          {{ v('save') }}
        </button>
      </div>
      <p v-if="error" role="alert" class="text-sm text-rose-600 dark:text-rose-300">{{ v('failedSave') }}</p>
    </form>
    <div class="border-t border-gray-100 pt-4 text-sm dark:border-dark-700">
      <h3 class="mb-2 font-semibold">{{ v('overrides') }}</h3>
      <p v-if="!overrides.length" class="text-xs text-gray-500">{{ v('noOverride') }}</p>
      <button
        v-for="item in overrides"
        :key="item.scope + item.id"
        class="flex w-full items-center gap-3 rounded-md p-2 text-left hover:bg-gray-50 dark:hover:bg-dark-700"
        @click="choose(item.scope, item.id)"
      >
        <span class="min-w-0 flex-1 truncate">{{ item.label }}</span>
        <strong class="font-mono">{{ item.value }}</strong>
        <span class="text-xs text-primary-600 dark:text-primary-400">{{ v('selectRule') }}</span>
      </button>
    </div>
  </BaseDialog>
</template>

<script setup lang="ts">
import { ref, computed } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { useAppStore } from '@/stores/app'
import { setLimit, type Scope, type VideoReport } from '@/api/admin/videoTasks'

const props = defineProps<{
  limits: VideoReport['limits']
  initial: { scope: Scope; id: number }
  groups: { id: number; name: string }[]
}>()
const emit = defineEmits<{ close: []; saved: [] }>()
const { t } = useI18n()
const app = useAppStore()
const v = (s: string) => t('videoTasks.' + s)
const defaults = ['global', 'group', 'key'] as const
const kinds = ['groups', 'keys'] as const
const scopes = [...defaults, ...kinds]
const saving = ref(false)
const error = ref(false)
const scope = ref<Scope>('global')
const id = ref(0)
const count = ref(1)
const overridden = computed(
  () => (scope.value === 'groups' || scope.value === 'keys') && !!props.limits[scope.value][id.value]
)
const valid = computed(
  () => !['groups', 'keys'].includes(scope.value) || (id.value > 0 && Number.isSafeInteger(id.value))
)
const overrides = computed(() =>
  kinds.flatMap((kind) =>
    Object.entries(props.limits[kind]).map(([key, value]) => ({
      scope: kind,
      id: Number(key),
      value,
      label:
        kind === 'keys'
          ? 'Key #' + key
          : (props.groups.find((g) => g.id === Number(key))?.name || v('groupName')) + ' · #' + key
    }))
  )
)
function choose(s: Scope, target: number) {
  scope.value = s
  id.value = target
  error.value = false
  const l = props.limits
  count.value =
    s === 'keys' ? (l.keys[target] ?? l.key) : s === 'groups' ? (l.groups[target] ?? l.group) : l[s]
}
choose(props.initial.scope, props.initial.id)
async function save(clear: boolean) {
  if (!valid.value || saving.value) return
  saving.value = true
  error.value = false
  try {
    await setLimit(scope.value, id.value, clear ? 0 : count.value)
    app.showSuccess(v('saved'))
    emit('saved')
  } catch {
    error.value = true
  } finally {
    saving.value = false
  }
}
</script>
