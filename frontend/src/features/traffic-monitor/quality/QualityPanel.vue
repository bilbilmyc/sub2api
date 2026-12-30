<template>
  <section class="quality space-y-5 p-4 sm:p-6">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <div class="flex items-center gap-5">
          <button class="view" :aria-pressed="!overview" @click="overview = false">{{ q('compare') }}</button>
          <button class="view" :aria-pressed="overview" @click="overview = true">{{ q('trends') }}</button>
        </div>
        <p v-if="snapshot" class="muted mt-1">
          {{ snapshot.model }} · {{ snapshot.effort }} · {{ q('version') }} {{ snapshot.version }}
        </p>
      </div>
      <button class="btn btn-secondary btn-sm" :disabled="busy" @click="reload">
        {{ t('traffic.refresh') }}
      </button>
    </div>
    <AccountTrends
      v-if="overview"
      :accounts="accounts"
      :history="snapshot?.history ?? []"
      :initial="mode === 'full' ? 'full' : 'screen'"
      :refresh-key="trendRefresh"
      @choose="chooseAccount"
      @sheet="openSheet"
    />
    <template v-else>
      <form
        class="grid gap-3 sm:grid-cols-2 xl:grid-cols-[1fr_1fr_1fr_auto] xl:items-end"
        @submit.prevent="confirm(mode)"
      >
        <label v-for="(key, i) in ['candidate', 'control']" :key="key" class="min-w-0 text-sm">
          {{ q(key) }}
          <span v-if="ids[i] && options[ids[i]]" class="muted">{{ options[ids[i]].account_name }}</span>
          <input
            v-model.number="ids[i]"
            class="input mt-1"
            type="number"
            min="1"
            step="1"
            required
            list="quality-accounts"
            :placeholder="q('free')"
          />
        </label>
        <datalist id="quality-accounts">
          <option v-for="(ac, id) in options" :key="id" :value="id">{{ ac.account_name }}</option>
        </datalist>
        <label class="text-sm"
          >{{ q('choose')
          }}<select v-model="mode" class="input mt-1">
            <option value="screen">{{ q('screen') }}</option>
            <option value="full">{{ q('full') }}</option>
          </select></label
        >
        <button class="btn btn-primary" type="submit" :disabled="!ready">{{ q('newTest') }}</button>
      </form>
      <p v-if="ids[0] && ids[0] === ids[1]" class="text-sm text-amber-700 dark:text-amber-300">
        {{ q('same') }}
      </p>
      <p class="muted">{{ q('runHint') }}</p>
      <p v-if="failure" role="alert" class="text-sm text-rose-600 dark:text-rose-300">{{ failure }}</p>
      <div
        v-if="snapshot?.history.length"
        class="space-y-4 border-t border-gray-200 pt-5 dark:border-dark-700"
      >
        <div class="flex flex-wrap items-center justify-between gap-2">
          <label class="flex min-w-0 flex-wrap items-center gap-2 text-sm font-semibold"
            >{{ q('history') }}
            <select class="input !w-auto max-w-full font-normal" :value="current?.id" @change="selectHistory">
              <option v-for="h in snapshot.history" :key="h.id" :value="h.id">
                {{ stamp(h.started) }} · #{{ h.accounts[0] }} / #{{ h.accounts[1] }} · {{ h.version }} ·
                {{ h.total }}
              </option>
            </select>
          </label>
          <button
            v-if="snapshot.active && current?.id !== snapshot.active"
            class="btn btn-secondary btn-sm"
            @click="refresh(snapshot.active)"
          >
            {{ q('current') }}
          </button>
          <button
            v-if="canExtend"
            class="btn btn-secondary btn-sm"
            :disabled="busy"
            @click="confirm('extend')"
          >
            {{ q('extend') }}
          </button>
          <button
            v-if="current && current.id === snapshot.active"
            class="btn btn-secondary btn-sm"
            :disabled="busy || stopping"
            @click="stop"
          >
            {{ q(stopping ? 'stopping' : 'cancelRun') }}
          </button>
        </div>
        <template v-if="current">
          <div class="flex flex-wrap items-center gap-3 text-sm" aria-live="polite">
            <strong>{{ q(current.status) }}</strong>
            <progress
              v-if="current.status === 'running'"
              class="h-2 w-28 accent-primary-600"
              :value="current.done"
              :max="current.total"
            />
            <span>{{ q('progress', current.done, { total: current.total }) }}</span>
            <span>{{ q('paired', current.paired) }}</span>
            <span>{{ q('valid', current.valid) }}</span>
            <span v-if="current.review" class="font-semibold text-amber-700 dark:text-amber-300">{{
              q('review')
            }}</span>
          </div>
          <p v-if="current.status === 'stopped'" class="text-sm text-amber-700 dark:text-amber-300">
            {{ q('statusHelp') }}
          </p>
          <div class="grid gap-3 md:grid-cols-2">
            <div
              v-for="(id, i) in current.accounts"
              :key="id"
              class="rounded-xl border border-gray-200 p-4 dark:border-dark-700"
            >
              <div class="flex flex-wrap items-center justify-between gap-2">
                <h3 class="font-semibold">{{ q(i ? 'control' : 'candidate') }} #{{ id }}</h3>
                <span class="muted">{{
                  current.proxies[i] ? q('proxy') + ' #' + current.proxies[i] : q('direct')
                }}</span>
              </div>
              <dl class="mt-3 grid grid-cols-2 gap-3 sm:grid-cols-3">
                <div v-for="(v, k) in metrics[i]" :key="k">
                  <dt class="muted">{{ q(String(k)) }}</dt>
                  <dd class="mt-1 font-mono text-sm font-semibold">{{ v }}</dd>
                </div>
              </dl>
            </div>
          </div>
          <div v-if="baseline.length" class="space-y-1 text-xs">
            <p class="muted">{{ q('baseline') }}</p>
            <div class="flex flex-wrap gap-2">
              <button
                v-for="h in baseline"
                :key="h.id"
                type="button"
                class="rounded border border-gray-200 px-2 py-1.5 dark:border-dark-700"
                @click="refresh(h.id)"
              >
                {{ stamp(h.started) }} · #{{ h.accounts[0] }} {{ h.correct[0] }} / {{ h.valid }}　#{{
                  h.accounts[1]
                }}
                {{ h.correct[1] }} / {{ h.valid }}
              </button>
            </div>
          </div>
          <p
            v-if="current.done > 2 * current.paired && current.status !== 'running'"
            class="text-xs text-amber-700 dark:text-amber-300"
          >
            {{ q('excluded') }}
          </p>
          <p class="muted">{{ q('screenTip') }}</p>
          <div
            class="grid grid-cols-[1fr_repeat(3,minmax(0,1fr))] items-center gap-x-1 gap-y-2 text-center text-xs sm:gap-x-4 sm:text-sm"
          >
            <strong v-for="k in ['unit', 'original', 'changed', 'noise']" :key="k">{{ q(k) }}</strong>
            <template v-for="family in families" :key="family">
              <span class="font-medium">{{ q(family) }}</span>
              <template v-for="(p, j) in grid[family]" :key="j">
                <button
                  v-if="p"
                  type="button"
                  class="flex w-full gap-0.5 overflow-hidden rounded-lg focus-visible:ring-2 focus-visible:ring-primary-500"
                  :aria-label="q(family) + ' ' + q(variants[j]) + ' ' + q('answers')"
                  @click="show(p)"
                >
                  <span v-for="(x, i) in p.sides" :key="i" class="mark" :class="x?.grade">{{
                    x ? q(x.grade) : '…'
                  }}</span>
                </button>
                <span v-else class="muted">—</span>
              </template>
            </template>
          </div>
          <p class="muted">
            {{ current.total === 36 ? q('clean', current.clean, { m: current.behind }) : '' }}
            {{ current.proxies[0] !== current.proxies[1] ? q('different') : '' }} {{ q('limitedQuality') }}
          </p>
          <details class="muted">
            <summary class="cursor-pointer">{{ q('score') }} · {{ q('firstText') }}</summary>
            <p class="mt-2">{{ q('detailsHint') }}</p>
          </details>
        </template>
      </div>
      <div
        v-else-if="snapshot"
        class="border-t border-gray-200 py-8 text-center text-sm dark:border-dark-700"
      >
        {{ q('emptyQuality') }}
      </div>
      <p class="muted">{{ q('retention') }}</p>
    </template>
    <BaseDialog :show="!!pending" :title="q('newTest')" @close="pending = undefined">
      <template v-if="pending">
        <p class="font-semibold">#{{ pending.candidate }} / #{{ pending.control }} · {{ q(pending.mode) }}</p>
        <p class="muted my-2">{{ snapshot?.model }} · {{ snapshot?.effort }}</p>
        <p class="text-sm">{{ q('cost', pending.confirm_calls) }}</p>
      </template>
      <template #footer>
        <button class="btn btn-secondary" @click="pending = undefined">{{ q('back') }}</button>
        <button class="btn btn-primary" :disabled="busy" @click="launch">{{ q('apply') }}</button>
      </template>
    </BaseDialog>
    <BaseDialog
      :show="!!detail"
      :title="detail ? q(detail.family) + ' · ' + q(variants[detail.variant]) : ''"
      width="wide"
      @close="detail = undefined"
    >
      <div v-if="detail" class="space-y-4">
        <div class="grid gap-4 sm:grid-cols-2">
          <div v-for="(x, i) in detail.sides" :key="i" class="min-w-0">
            <template v-if="x">
              <strong>#{{ x.account }} · {{ q(x.grade) }}</strong>
              <p class="muted">
                {{ x.model || '—' }} · {{ x.effort || '—' }} · {{ q('spent') }} {{ duration(x.elapsed_ms) }}
              </p>
              <pre>{{ x.status === 'completed' ? x.answer || '∅' : x.status }}</pre>
            </template>
          </div>
        </div>
        <template v-if="question">
          <strong>{{ q('reference') }}</strong>
          <pre>{{ question.reference }}</pre>
          <details>
            <summary class="cursor-pointer">{{ q('prompt') }}</summary>
            <pre>{{ question.prompt }}</pre>
          </details>
        </template>
        <p v-if="missing" class="muted">{{ q('detailError') }}</p>
      </div>
    </BaseDialog>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, shallowRef } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import AccountTrends from './AccountTrends.vue'
import type { AccountAvailability } from '@/api/admin/ops'
import { duration } from '../api'
import {
  calls,
  families,
  median,
  readQuality,
  startQuality,
  stopQuality,
  readQuestion,
  type Attempt,
  type Launch,
  type Mode,
  type TrendMode,
  type Pair,
  type Question,
  type Snapshot
} from './api'

const props = defineProps<{ initial: number; accounts?: Record<number, AccountAvailability> }>()
const overview = ref(false)
const trendRefresh = ref(0)
function reload() {
  trendRefresh.value++
  void refresh()
}
function chooseAccount(id: number, selectedMode: TrendMode) {
  ids.value = [id, undefined]
  mode.value = selectedMode
  overview.value = false
}
function openSheet(id: string) {
  overview.value = false
  void refresh(id)
}
const { t } = useI18n()
const q = (key: string, n = 0, more: Record<string, number> = {}) =>
  t('traffic.assess.' + key, { n, ...more })
const stamp = (ms: number) =>
  new Date(ms).toLocaleString([], {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false
  })
const ids = ref([props.initial || undefined, undefined] as (number | undefined)[])
const options = computed(() =>
  Object.fromEntries(
    Object.entries(props.accounts ?? {}).filter(([, x]) => x.platform === 'openai' && x.is_available)
  )
)
const mode = ref<Mode>('screen')
const snapshot = shallowRef<Snapshot>()
const busy = ref(false),
  stopping = ref(false),
  failure = ref('')
const current = computed(() => snapshot.value?.selected?.summary)
const pairs = computed(() => snapshot.value?.selected?.pairs ?? [])
const ready = computed(
  () =>
    snapshot.value &&
    !snapshot.value.active &&
    !busy.value &&
    ids.value[0] !== ids.value[1] &&
    ids.value.every((id) => id && Number.isSafeInteger(id) && id > 0)
)
const variants = ['original', 'changed', 'noise']
const grid = computed(() =>
  Object.fromEntries(
    families.map((f) => [
      f,
      variants.map((_, i) => pairs.value.find((p) => p.family === f && p.variant === i))
    ])
  )
)
const baseline = computed(() => {
  const s = current.value
  if (!s) return []
  return (snapshot.value?.history ?? [])
    .filter(
      (h) =>
        h.started < s.started &&
        h.status === 'completed' &&
        h.version === s.version &&
        h.model === s.model &&
        h.effort === s.effort &&
        h.total === s.total &&
        h.valid * 2 === h.total &&
        h.accounts.every((id, i) => id === s.accounts[i] && h.proxies[i] === s.proxies[i])
    )
    .slice(0, 5)
})
const canExtend = computed(() => {
  const s = current.value
  return (
    s &&
    s.total === 12 &&
    s.status === 'completed' &&
    s.paired === 6 &&
    s.version === snapshot.value?.version &&
    !snapshot.value?.active &&
    Date.now() - s.started < 1800000
  )
})
const metrics = computed(() =>
  [0, 1].map((i) => {
    const s = current.value!
    const done = pairs.value.map((p) => p.sides[i]).filter((x): x is Attempt => !!x)
    const matched = pairs.value
      .filter((p) => p.sides.every((x) => x?.status === 'completed'))
      .map((p) => p.sides[i]!)
    const ms = median(matched, 'first_ms')
    return {
      score: s.valid ? s.correct[i] + ' / ' + s.valid : '—',
      only: s.only[i],
      format: s.formats[i],
      firstText: ms ? (ms / 1000).toFixed(2) + ' s' : '—',
      reason: median(matched, 'reasoning') ?? '—',
      inout: ['input', 'output']
        .map((k) => done.reduce((sum, x) => sum + (k === 'input' ? x.input : x.output), 0).toLocaleString())
        .join(' / ')
    }
  })
)
const pending = ref<Launch>()
const detail = shallowRef<Pair>(),
  question = shallowRef<Question>(),
  missing = ref(false)
async function show(p: Pair) {
  detail.value = p
  question.value = undefined
  missing.value = false
  if (!p.sides.every(Boolean)) return
  try {
    const x = await readQuestion(current.value!.id, pairs.value.indexOf(p))
    if (detail.value === p) question.value = x
  } catch {
    if (detail.value === p) missing.value = true
  }
}
let version = 0
async function refresh(id = current.value?.id || ''): Promise<void> {
  const ticket = ++version
  try {
    const data = await readQuality(id)
    if (ticket !== version) return
    if (snapshot.value?.active && !data.active) trendRefresh.value++
    snapshot.value = data
    if (!data.active) stopping.value = false
    if (id && !data.selected && data.history.length) return refresh('')
    failure.value = ''
  } catch {
    if (ticket === version) failure.value = q('failed')
  }
}
function selectHistory(e: Event) {
  void refresh((e.target as HTMLSelectElement).value)
}
function confirm(m: Mode) {
  if (m === 'extend' ? !canExtend.value : !ready.value) return
  const [candidate, control] = m === 'extend' ? current.value!.accounts : ids.value
  pending.value = {
    candidate: candidate!,
    control: control!,
    mode: m,
    prior: m === 'extend' ? current.value!.id : '',
    confirm_calls: calls[m]
  }
}
async function launch() {
  if (!pending.value || busy.value) return
  const input = pending.value
  pending.value = undefined
  busy.value = true
  try {
    const s = await startQuality(input)
    await refresh(s.id)
  } catch {
    failure.value = q('failed')
  } finally {
    busy.value = false
  }
}
async function stop() {
  if (!snapshot.value?.active || busy.value) return
  busy.value = true
  try {
    await stopQuality(snapshot.value.active)
    stopping.value = true
    await refresh()
  } catch {
    failure.value = q('failed')
  } finally {
    busy.value = false
  }
}
let timer: ReturnType<typeof setInterval>
onMounted(() => {
  void refresh()
  timer = setInterval(() => {
    if (snapshot.value?.active && !document.hidden && !busy.value) void refresh()
  }, 3000)
})
onUnmounted(() => {
  clearInterval(timer)
  version++
})
</script>

<style scoped>
.view {
  @apply border-b-2 border-transparent pb-1 text-base font-semibold text-gray-500 dark:text-gray-400;
}
.view[aria-pressed='true'] {
  @apply border-primary-500 text-primary-700 dark:text-primary-300;
}
.muted {
  @apply text-xs leading-5 text-gray-500 dark:text-gray-400;
}
.mark {
  @apply flex flex-1 items-center justify-center break-all bg-gray-100 px-0.5 py-2 text-xs font-medium text-gray-500 dark:bg-dark-700 dark:text-gray-300;
}
.pass {
  @apply bg-emerald-50 text-emerald-800 dark:bg-emerald-900/40 dark:text-emerald-200;
}
.wrong {
  @apply bg-rose-100 text-rose-800 dark:bg-rose-900/50 dark:text-rose-200;
}
.format {
  @apply bg-amber-100 text-amber-900 dark:bg-amber-900/50 dark:text-amber-200;
}
pre {
  @apply my-2 max-h-72 overflow-auto whitespace-pre-wrap break-all rounded-lg bg-gray-100 p-3 font-mono text-xs leading-5 dark:bg-dark-900;
}
</style>
