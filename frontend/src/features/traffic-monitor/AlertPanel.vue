<template>
  <div class="p-4 sm:p-5">
    <p v-if="error" role="alert" class="mb-3 text-sm text-rose-600">
      {{ v('alertError') }} <button class="underline" @click="emit('reload')">{{ v('refresh') }}</button>
    </p>
    <p v-if="!snapshot && !error" class="muted">{{ v('loading') }}</p>
    <div v-if="snapshot && draft" class="grid gap-6 lg:grid-cols-[minmax(0,1.3fr)_minmax(305px,1fr)]">
      <section class="min-w-0">
        <FeishuBinding :snapshot="snapshot" @changed="bindingChanged" />
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h3>{{ v('active') }} · {{ active.length }}</h3>
          <span class="muted">{{
            snapshot.state.checked ? v('checked') + ' ' + clock(snapshot.state.checked) : v('pending')
          }}</span>
        </div>
        <p v-if="!active.length" class="muted py-6">{{ v('noAlerts') }}</p>
        <ul v-else class="my-3 max-h-60 space-y-1 overflow-y-auto">
          <li
            v-for="(a, i) in active"
            :key="i"
            class="flex items-center justify-between gap-2 rounded-lg bg-rose-50 p-3 text-sm text-rose-800 dark:bg-rose-950/40 dark:text-rose-300"
          >
            <span>{{ scope(a) }} · {{ v('kinds.' + a.kind) }}</span
            ><strong>{{ value(a) }}</strong>
          </li>
        </ul>
        <h3 class="mt-2">{{ v('history') }}</h3>
        <p v-if="!snapshot.state.history.length" class="muted py-6">{{ v('noEvents') }}</p>
        <ol class="mt-2 max-h-96 divide-y divide-gray-100 overflow-y-auto dark:divide-dark-700">
          <li v-for="(a, i) in snapshot.state.history" :key="i" class="py-3 text-sm">
            <div class="flex flex-wrap items-center justify-between gap-1">
              <span
                ><b :class="a.recovered ? 'text-emerald-600' : 'text-rose-600'">{{
                  v(a.recovered ? 'restore' : 'issue')
                }}</b>
                · {{ scope(a) }} · {{ v('kinds.' + a.kind) }}</span
              >
              <span>{{ value(a) }}</span>
            </div>
            <div class="muted mt-1">
              {{ new Date(a.at).toLocaleString() }} ·
              <span :class="{ 'text-rose-600': a.delivery === 'failed' }">{{
                v(a.delivery === 'failed' ? 'deliveryFailed' : a.delivery)
              }}</span>
            </div>
          </li>
        </ol>
      </section>
      <form
        class="space-y-4 lg:border-l lg:border-gray-200 lg:pl-6 lg:dark:border-dark-600"
        @input="saved = false"
        @submit.prevent="save()"
      >
        <h3>{{ v('rules') }}</h3>
        <p class="muted !leading-5">{{ v('policy') }}</p>
        <div class="grid grid-cols-2 gap-3">
          <label v-for="field in fields" :key="field.key" class="text-xs"
            >{{ v(field.label) }}
            <input
              v-model.number="draft[field.key]"
              class="input mt-1"
              type="number"
              required
              :min="field.key === 'minimum' ? 1 : 0"
              :max="field.max"
              step="1"
            />
          </label>
        </div>
        <label class="check"><input v-model="draft.full" type="checkbox" />{{ v('queueFull') }}</label>
        <label class="check"><input v-model="draft.offline" type="checkbox" />{{ v('offline') }}</label>
        <div class="rounded-lg bg-gray-50 p-3 dark:bg-dark-900">
          <label class="check"
            ><input v-model="draft.notify" type="checkbox" :disabled="!snapshot.configured" />{{
              v('notify')
            }}</label
          >
          <p class="muted mt-2">{{ v(snapshot.configured ? 'configured' : 'unconfigured') }}</p>
          <p v-if="muted" class="mt-2 text-xs text-amber-600">
            {{ t('traffic.mutedUntil', { time: clock(snapshot.rules.mute_until) }) }}
          </p>
        </div>
        <p v-if="failed" role="alert" class="text-sm text-rose-600">{{ v('saveError') }}</p>
        <p v-if="saved" role="status" class="text-sm text-emerald-600">{{ v('saved') }}</p>
        <div class="flex flex-wrap gap-2">
          <button type="submit" class="btn btn-primary btn-sm" :disabled="busy">{{ v('save') }}</button>
          <button type="button" class="btn btn-secondary btn-sm" :disabled="busy" @click="save(true)">
            {{ v(muted ? 'unmute' : 'mute') }}
          </button>
        </div>
      </form>
    </div>
  </div>
</template>
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import FeishuBinding from './FeishuBinding.vue'
import { useI18n } from 'vue-i18n'
import { clock, rate, saveRules, type Alert, type Alerts, type Rules } from './api'
const props = defineProps<{ snapshot?: Alerts; error: boolean }>()
const emit = defineEmits<{ reload: [] }>()
const { t } = useI18n()
const v = (key: string) => t('traffic.' + key)
const active = computed(() => Object.values(props.snapshot?.state.active ?? {}))
const muted = computed(() => !!props.snapshot && props.snapshot.rules.mute_until > props.snapshot.now)
const scope = (a: Alert) =>
  a.account ? v('account') + ' #' + a.account : a.group ? v('group') + ' #' + a.group : v('site')
const value = (a: Alert) =>
  a.total ? rate(a.value, a.total) + ' (' + a.value + '/' + a.total + ')' : a.value
const fields = [
  { key: 'minimum', label: 'minimum', max: 10000 },
  { key: 'success', label: 'success', max: 100 },
  { key: 'switch', label: 'switchThreshold', max: 100 },
  { key: 'limit', label: 'limit', max: 100 },
  { key: 'streak', label: 'streak', max: 1000 },
  { key: 'queue', label: 'queue', max: 1800 }
] as const
const draft = ref<Rules>()
const busy = ref(false),
  failed = ref(false),
  saved = ref(false)
let previous = ''
watch(
  () => props.snapshot,
  (next) => {
    if (!next) return
    const incoming = { ...next.rules, notify: next.configured && next.rules.notify }
    if (!draft.value || JSON.stringify(draft.value) === previous) draft.value = incoming
    previous = JSON.stringify(incoming)
  },
  { immediate: true }
)
function bindingChanged() {
  if (draft.value) draft.value.notify = false
  saved.value = false
  emit('reload')
}
async function save(toggle = false) {
  if (!draft.value || !props.snapshot || busy.value) return
  busy.value = true
  failed.value = false
  saved.value = false
  const rules = props.snapshot.rules
  const input = toggle
    ? {
        ...rules,
        notify: props.snapshot.configured && rules.notify,
        mute_until: muted.value ? 0 : props.snapshot.now + 3600000
      }
    : { ...draft.value, mute_until: rules.mute_until }
  try {
    const applied = await saveRules(input)
    if (toggle) draft.value.mute_until = applied.mute_until
    previous = JSON.stringify(applied)
    emit('reload')
    saved.value = true
  } catch {
    failed.value = true
  } finally {
    busy.value = false
  }
}
</script>
<style scoped>
h3 {
  @apply text-sm font-semibold;
}
.check {
  @apply flex items-center gap-2 text-sm;
}
.check input {
  @apply rounded text-primary-600;
}
.muted {
  @apply text-xs text-gray-500 dark:text-gray-400;
}
</style>
