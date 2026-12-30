<template>
  <AppLayout>
    <section class="video-page space-y-4" :aria-label="v('title')">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="flex flex-wrap items-center gap-4 text-xs text-gray-500 dark:text-gray-400">
          <span v-if="data" class="tabular-nums">{{ v('updated', { time: clock(data.now_ms) }) }}</span>
          <label class="inline-flex cursor-pointer items-center gap-2">
            <input v-model="auto" type="checkbox" class="rounded text-primary-600" />{{ v('auto') }}
          </label>
        </div>
        <div class="flex gap-2">
          <button class="btn btn-secondary btn-sm" :disabled="loading" @click="refresh">
            <Icon name="refresh" size="sm" :class="{ 'animate-spin motion-reduce:animate-none': loading }" />
            {{ v('refresh') }}
          </button>
          <button class="btn btn-primary btn-sm" :disabled="!data" @click="edit('global')">
            {{ v('limitTitle') }}
          </button>
        </div>
      </div>
      <p
        v-if="error"
        role="alert"
        class="rounded-xl bg-rose-50 p-4 text-sm text-rose-700 dark:bg-rose-950/50 dark:text-rose-300"
      >
        {{ v('failedLoad') }}
      </p>
      <p v-if="loading && !data" class="py-12 text-center text-gray-500">{{ v('loading') }}</p>
      <template v-if="data">
        <div class="card grid gap-5 p-5 md:grid-cols-[minmax(230px,1fr)_2.4fr]">
          <div class="md:border-r md:border-gray-200 md:pr-5 md:dark:border-dark-700">
            <div class="flex items-center justify-between text-sm">
              <span class="font-medium">{{ v('active') }}</span>
              <strong class="font-mono text-lg">{{ active.length }} / {{ data.limits.global }}</strong>
            </div>
            <div class="my-2 flex h-3 gap-1" :aria-label="v('usageNow')">
              <span
                v-for="n in Math.max(data.limits.global, active.length)"
                :key="n"
                class="flex-1 rounded-sm"
                :class="n <= active.length ? 'bg-primary-500' : 'bg-gray-100 dark:bg-dark-600'"
              />
            </div>
            <div class="flex flex-wrap gap-x-3 text-xs text-gray-500 dark:text-gray-400">
              <button
                v-for="row in occupied"
                :key="row.id"
                class="hover:text-primary-600"
                @click="group = row.id"
              >
                {{ name(row.id) }} · {{ row.n }}/{{ groupCap(row.id) }}
              </button>
              <span v-if="!occupied.length"
                >{{ v('group') }} {{ data.limits.group }} · {{ v('key') }} {{ data.limits.key }}</span
              >
            </div>
          </div>
          <div>
            <div class="grid grid-cols-2 gap-4 lg:grid-cols-4">
              <div v-for="metric in metrics" :key="metric.label">
                <div class="label-sm">{{ v(metric.label) }}</div>
                <div class="mt-1 text-lg font-semibold tracking-tight tabular-nums">{{ metric.value }}</div>
              </div>
            </div>
            <p class="label-sm mt-2">{{ v('basedOn') }}</p>
          </div>
        </div>
        <div class="card overflow-hidden">
          <div class="flex flex-wrap items-center justify-between gap-3 p-4">
            <div class="flex flex-wrap gap-2">
              <input
                v-model.trim="search"
                class="input w-full sm:!w-52"
                type="search"
                :placeholder="v('search')"
                :aria-label="v('search')"
              />
              <select v-model="group" class="input w-full sm:!w-44" :aria-label="v('groupName')">
                <option :value="0">{{ v('allGroups') }}</option>
                <option v-for="g in groupOptions" :key="g.id" :value="g.id">{{ g.label }}</option>
              </select>
            </div>
            <div class="flex flex-wrap gap-1 rounded-lg bg-gray-100 p-1 dark:bg-dark-900">
              <button
                v-for="item in states"
                :key="item"
                :aria-pressed="state === item"
                class="rounded-md px-2.5 py-1.5 text-xs font-medium"
                :class="
                  state === item
                    ? 'bg-white text-primary-700 shadow-sm dark:bg-dark-700 dark:text-primary-300'
                    : 'text-gray-500 dark:text-gray-400'
                "
                @click="state = item"
              >
                {{ v(item) }} {{ counts[item] }}
              </button>
            </div>
          </div>
          <div class="flex items-center justify-between gap-2 px-4 pb-3">
            <span class="label-sm">{{ v('summary') }}</span>
            <button v-if="search || group || state !== 'all'" class="link" @click="reset">
              {{ v('reset') }}
            </button>
          </div>
          <div
            v-if="!filtered.length"
            class="border-t border-gray-100 px-4 py-16 text-center dark:border-dark-700"
          >
            <p class="font-medium">{{ v(data.tasks.length ? 'noMatch' : 'empty') }}</p>
            <p v-if="!data.tasks.length" class="label-sm mt-2">{{ v('emptyHint') }}</p>
          </div>
          <div v-else class="overflow-x-auto">
            <table class="w-full whitespace-nowrap text-left text-sm tabular-nums">
              <thead class="bg-gray-50 text-xs text-gray-500 dark:bg-dark-900/60 dark:text-gray-400">
                <tr>
                  <th v-for="key in columns" :key="key" scope="col">{{ v(key) }}</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
                <tr
                  v-for="task in visible"
                  :key="task.task_id"
                  class="hover:bg-gray-50 dark:hover:bg-dark-700/40"
                >
                  <td>
                    <button class="link font-mono" :title="task.task_id" @click="selectedId = task.task_id">
                      {{ short(task.task_id) }}
                    </button>
                    <div class="label-sm mt-1">{{ v(task.source) }} · {{ v(task.mode) }}</div>
                  </td>
                  <td>
                    <button
                      class="max-w-44 truncate align-bottom hover:text-primary-500"
                      :title="v('limitGroup')"
                      @click="edit('groups', task.group_id)"
                    >
                      {{ name(task.group_id) }}
                    </button>
                    <div class="label-sm mt-1">Key #{{ task.key_id }}</div>
                  </td>
                  <td>
                    <span class="badge-state" :class="task.status">{{
                      v(task.status === 'processing' ? task.stage : task.status)
                    }}</span>
                    <div v-if="task.error" class="mt-1 text-xs text-rose-500">
                      {{ task.http_status }} · {{ v(task.error) }}
                    </div>
                  </td>
                  <td>{{ bytes(task.bytes) }}</td>
                  <td>{{ elapsed(task) }}</td>
                  <td>
                    {{ price(task.cost) }}
                    <div class="label-sm mt-1">{{ task.tokens ? task.tokens.toLocaleString() : '—' }}</div>
                  </td>
                  <td>
                    {{ clock(task.started_ms) }}
                    <div class="label-sm mt-1">{{ day(task.started_ms) }}</div>
                  </td>
                  <td>
                    <button class="link" @click="selectedId = task.task_id">{{ v('details') }}</button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          <Pagination
            v-if="filtered.length"
            v-model:page="page"
            v-model:page-size="pageSize"
            :total="filtered.length"
          />
        </div>
      </template>
    </section>
    <BaseDialog :show="!!selected" :title="v('details')" @close="selectedId = ''">
      <div v-if="selected" class="space-y-5">
        <div class="flex items-center justify-between gap-2 rounded-xl bg-gray-50 p-3 dark:bg-dark-900">
          <code class="break-all text-xs">{{ selected.task_id }}</code>
          <button
            class="link shrink-0"
            :title="v('copy')"
            :aria-label="v('copy')"
            @click="copy(selected.task_id)"
          >
            <Icon name="copy" size="sm" />
          </button>
        </div>
        <section
          v-if="selected.status === 'failed'"
          class="space-y-2 rounded-lg border-l-4 border-rose-400 bg-rose-50 p-3 text-sm text-rose-900 dark:bg-rose-950/50 dark:text-rose-200"
        >
          <h3 class="font-semibold">{{ v('reason') }} · {{ v(selected.error_detail?.reason || selected.error || 'unknown') }}</h3>
          <div class="break-all font-mono text-xs">
            <span v-if="selected.http_status">HTTP {{ selected.http_status }}</span> {{ selected.error }}
          </div>
          <div class="flex flex-wrap gap-x-4 gap-y-1 text-xs">
            <span>{{ v('failureStage') }} · {{ v(selected.stage || 'unknown') }}</span>
            <span v-if="selected.stage === 'sampling' && selected.sampling">
              {{ v('failedBatch', { batch: String(selected.sampling.batch) }) }}
            </span>
            <span v-if="selected.error_detail?.account_id">
              {{ v('upstreamAccount') }} #{{ selected.error_detail.account_id }}
            </span>
            <span v-if="selected.error_detail?.upstream_http">
              {{ v('upstreamStatus') }} {{ selected.error_detail.upstream_http }}
            </span>
          </div>
          <div v-if="selected.error_detail?.request_id" class="flex items-center gap-2 text-xs">
            <span class="shrink-0">Request ID</span>
            <code class="min-w-0 break-all">{{ selected.error_detail.request_id }}</code>
            <button
              class="shrink-0 p-1 hover:opacity-70"
              :title="v('copyRequest')"
              :aria-label="v('copyRequest')"
              @click="copy(selected.error_detail.request_id)"
            >
              <Icon name="copy" size="sm" />
            </button>
          </div>
          <details v-if="selected.error_detail?.raw" :key="selected.task_id" class="text-xs">
            <summary class="cursor-pointer py-1 font-medium">
              {{ v('rawError') }}
              <span v-if="selected.error_detail.source"> · {{ v(selected.error_detail.source) }}</span>
            </summary>
            <pre class="mt-1 whitespace-pre-wrap break-words rounded bg-white/70 p-2 leading-5 dark:bg-dark-900">{{ selected.error_detail.raw }}</pre>
          </details>
          <p v-else class="text-xs">{{ v('rawUnavailable') }}</p>
        </section>
        <dl class="grid grid-cols-2 gap-4 text-sm">
          <div v-for="[label, value] in details(selected)" :key="label">
            <dt class="label-sm">{{ label }}</dt>
            <dd class="mt-1 break-words font-medium">{{ value }}</dd>
          </div>
        </dl>
        <div class="flex flex-wrap gap-2">
          <button class="btn btn-secondary btn-sm" @click="edit('groups', selected.group_id)">
            {{ v('limitGroup') }}
          </button>
          <button class="btn btn-secondary btn-sm" @click="edit('keys', selected.key_id)">
            {{ v('limitKey') }}
          </button>
        </div>
      </div>
    </BaseDialog>
    <VideoLimits
      v-if="data && limitEdit"
      :limits="data.limits"
      :initial="limitEdit"
      :groups="groups"
      @close="limitEdit = null"
      @saved="afterSave"
    />
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, ref, watch, onMounted, onUnmounted } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import Pagination from '@/components/common/Pagination.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { getAll } from '@/api/admin/groups'
import { report, type VideoReport, type VideoTask, type Scope, type State } from '@/api/admin/videoTasks'
import { useAppStore } from '@/stores/app'
import VideoLimits from './VideoLimits.vue'

const { t, te } = useI18n()
const v = (k: string, params: Record<string, string> = {}) =>
  te('videoTasks.' + k) ? t('videoTasks.' + k, params) : k
const app = useAppStore()
const data = ref<VideoReport>()
const groups = ref<{ id: number; name: string }[]>([])
const name = (id: number) => groups.value.find((g) => g.id === id)?.name || '#' + id
const groupOptions = computed(() =>
  Array.from(
    new Set([...groups.value.map((g) => g.id), ...(data.value?.tasks.map((r) => r.group_id) ?? [])])
  ).map((id) => ({ id, label: name(id) }))
)
const loading = ref(false)
const error = ref(false)
const auto = ref(true)
const search = ref('')
const group = ref(0)
const states = ['all', 'queued', 'processing', 'completed', 'failed'] as const
const state = ref<State | 'all'>('all')
const selectedId = ref('')
const limitEdit = ref<{ scope: Scope; id: number } | null>(null)
const page = ref(1)
const pageSize = ref(20)
const columns = ['task', 'channel', 'progress', 'size', 'elapsed', 'usage', 'started', 'details']
const tasks = computed(() => data.value?.tasks ?? [])
const active = computed(() => tasks.value.filter((r) => r.status === 'processing'))
const occupied = computed(() =>
  Array.from(new Set(active.value.map((r) => r.group_id))).map((id) => ({
    id,
    n: active.value.filter((r) => r.group_id === id).length
  }))
)
const groupCap = (id: number) => data.value?.limits.groups[id] ?? data.value?.limits.group
const selected = computed(() => tasks.value.find((r) => r.task_id === selectedId.value))
const matched = computed(() =>
  tasks.value.filter(
    (r) =>
      (!group.value || r.group_id === group.value) &&
      (!search.value ||
        (/^#?\d+$/.test(search.value)
          ? String(r.key_id) === search.value.replace(/^#/, '')
          : r.task_id.includes(search.value.toLowerCase())))
  )
)
const counts = computed(() => {
  const result = { all: matched.value.length, queued: 0, processing: 0, completed: 0, failed: 0 }
  for (const row of matched.value) result[row.status]++
  return result
})
const filtered = computed(() =>
  matched.value.filter((r) => state.value === 'all' || r.status === state.value)
)
const visible = computed(() =>
  filtered.value.slice((page.value - 1) * pageSize.value, page.value * pageSize.value)
)
watch([state, group, search, pageSize], () => {
  page.value = 1
})
watch(filtered, (rows) => {
  page.value = Math.min(page.value, Math.max(1, Math.ceil(rows.length / pageSize.value)))
})
const short = (id: string) => id.slice(0, 9) + '…' + id.slice(-5)
const clock = (ms: number) => new Date(ms).toLocaleTimeString([], { hour12: false })
const day = (ms: number) => new Date(ms).toLocaleDateString()
const price = (cost: number | null) => (cost == null ? '—' : '$' + cost.toFixed(6))
const bytes = (n: number) =>
  !n ? '—' : n >= 2 ** 30 ? (n / 2 ** 30).toFixed(2) + ' GiB' : (n / 2 ** 20).toFixed(2) + ' MiB'
const duration = (ms: number) => (Math.max(0, ms) / 1000).toFixed(1) + ' s'
const elapsed = (row: VideoTask) => duration((row.finished_ms || data.value!.now_ms) - row.started_ms)
const metrics = computed(() => {
  const rows = filtered.value
  const done = rows.filter((r) => r.status === 'completed' || r.status === 'failed')
  const billed = rows.filter((r) => r.cost != null)
  return [
    {
      label: 'success',
      value: done.length
        ? ((100 * done.filter((r) => r.status === 'completed').length) / done.length).toFixed(1) + '%'
        : '—'
    },
    {
      label: 'duration',
      value: done.length
        ? duration(
            done.reduce((n, r) => n + ((r.finished_ms || r.started_ms) - r.started_ms), 0) / done.length
          )
        : '—'
    },
    { label: 'volume', value: bytes(rows.reduce((n, r) => n + r.bytes, 0)) },
    { label: 'cost', value: price(billed.length ? billed.reduce((n, r) => n + (r.cost ?? 0), 0) : null) }
  ]
})
const samplingDetails = (s: VideoTask['sampling']) => {
  if (!s) return []
  const format = (n: number) => Number(n.toFixed(4))
  return [
    [v('frameTotal'), `${s.total} / ${s.batch}`],
    [v('frameWindow'), `${format(s.start_seconds)}–${format(s.end_seconds)} s`],
    [v('frameFPS'), `${format(s.requested_fps)} / ${format(s.fps)} FPS`],
    [v('frameCount'), `${s.count} / ${s.planned}`]
  ]
}
const details = (r: VideoTask) => [
  [v('groupName'), name(r.group_id) + ' · #' + r.group_id],
  ['Key ID', String(r.key_id)],
  [v('model'), r.model || '—'],
  [v('sourceLabel'), v(r.source) + ' · ' + v(r.mode)],
  ...(r.status === 'failed' ? [] : [[v('stage'), v(r.stage)]]),
  ...samplingDetails(r.sampling),
  ...(r.running_ms || r.status === 'queued' || r.stage === 'queued'
    ? [[v('waitTime'), duration((r.running_ms || r.finished_ms || data.value!.now_ms) - r.started_ms)]]
    : []),
  [v('progress'), v(r.status)],
  [v('started'), day(r.started_ms) + ' ' + clock(r.started_ms)],
  [v('elapsed'), elapsed(r)],
  [v('size'), bytes(r.bytes)],
  [v('usage'), price(r.cost) + ' / ' + (r.tokens || '—')]
]
async function copy(id: string) {
  try {
    await navigator.clipboard.writeText(id)
    app.showSuccess(v('copied'))
  } catch {
    app.showError(v('copyFail'))
  }
}
function reset() {
  state.value = 'all'
  group.value = 0
  search.value = ''
}
function edit(scope: Scope, id = 0) {
  selectedId.value = ''
  limitEdit.value = { scope, id }
}
async function refresh() {
  if (loading.value) return
  loading.value = true
  try {
    data.value = await report()
    error.value = false
  } catch {
    error.value = true
  } finally {
    loading.value = false
  }
}
function afterSave() {
  limitEdit.value = null
  void refresh()
}
let timer: ReturnType<typeof setInterval>
onMounted(() => {
  void refresh()
  void getAll('openai')
    .then((list) => {
      groups.value = list
    })
    .catch(() => {
      groups.value = []
    })
  timer = setInterval(() => {
    if (auto.value && !document.hidden && !limitEdit.value) void refresh()
  }, 10000)
})
onUnmounted(() => clearInterval(timer))
</script>

<style scoped>
.video-page {
  @apply text-gray-800 dark:text-dark-100;
}
.label-sm {
  @apply text-xs text-gray-500 dark:text-gray-400;
}
.link {
  @apply text-xs font-medium text-primary-700 hover:underline dark:text-primary-400;
}
th,
td {
  @apply px-4 py-3;
}
th {
  @apply font-medium;
}
.badge-state {
  @apply inline-flex items-center gap-1.5 rounded-full px-2 py-1 text-xs font-medium;
}
.badge-state::before {
  content: '';
  @apply h-1.5 w-1.5 rounded-full bg-current;
}
.queued {
  @apply bg-amber-50 text-amber-800 dark:bg-amber-950/50 dark:text-amber-300;
}
.processing {
  @apply bg-sky-50 text-sky-700 dark:bg-sky-950/50 dark:text-sky-300;
}
.completed {
  @apply bg-emerald-50 text-emerald-700 dark:bg-emerald-950/50 dark:text-emerald-300;
}
.failed {
  @apply bg-rose-50 text-rose-700 dark:bg-rose-950/50 dark:text-rose-300;
}
</style>
