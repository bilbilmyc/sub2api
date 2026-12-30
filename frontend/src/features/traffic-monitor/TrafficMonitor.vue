<template>
  <AppLayout>
    <section class="traffic space-y-4" :aria-label="v('title')">
      <div v-if="tab !== 'assess.quality'" class="flex flex-wrap items-center justify-between gap-3">
        <div v-if="tab === 'alerts'" class="text-sm font-medium">
          {{ v('site') }} · {{ t('traffic.minutes', { n: 5 }) }}
        </div>
        <div v-else class="flex flex-wrap items-center gap-2">
          <select v-model.number="minutes" class="input !w-auto" :aria-label="v('window')">
            <option v-for="n in [5, 15, 60]" :key="n" :value="n">{{ t('traffic.minutes', { n }) }}</option>
          </select>
          <select v-model.number="group" class="input !w-auto max-w-52" :aria-label="v('group')">
            <option :value="0">{{ v('all') }}</option>
            <option v-for="id in groupIDs" :key="id" :value="id">{{ groupName(id) }}</option>
          </select>
        </div>
        <div class="flex flex-wrap items-center gap-3 text-xs text-gray-500 dark:text-gray-400">
          <span v-if="data">{{ t('traffic.updated', { time: clock(data.now) }) }}</span>
          <label class="inline-flex items-center gap-2"
            ><input v-model="auto" type="checkbox" class="rounded text-primary-600" />{{ v('auto') }}</label
          >
          <button class="btn btn-secondary btn-sm" :disabled="loading" @click="refresh(true)">
            <Icon
              name="refresh"
              size="sm"
              :class="{ 'animate-spin motion-reduce:animate-none': loading }"
            />{{ v('refresh') }}
          </button>
        </div>
      </div>
      <p v-if="error" role="alert" class="notice text-rose-700 dark:text-rose-300">{{ v('error') }}</p>
      <p v-if="partial" class="notice">{{ v('partial') }}</p>
      <p v-if="data && (data.limited || data.dropped)" class="notice">
        {{ data.limited ? v('limited') : '' }}
        {{ data.dropped ? t('traffic.dropped', { n: data.dropped }) : '' }}
      </p>
      <p v-if="loading && !data" class="py-10 text-center muted">{{ v('loading') }}</p>
      <div
        v-if="s && tab !== 'alerts' && tab !== 'assess.quality'"
        class="card grid gap-5 p-5 lg:grid-cols-[minmax(265px,1fr)_1.75fr]"
      >
        <div>
          <div class="flex items-baseline justify-between">
            <span class="muted">{{ v('total') }}</span>
            <strong class="font-mono text-xl">{{ s.total.toLocaleString() }}</strong>
          </div>
          <div
            class="my-2 flex h-2.5 overflow-hidden rounded bg-gray-100 dark:bg-dark-600"
            aria-hidden="true"
          >
            <span
              v-for="part in segments"
              :key="part.label"
              :class="part.color"
              :style="{ width: s.total ? rate(part.value, s.total) : '0%' }"
            />
          </div>
          <div class="flex flex-wrap justify-between gap-1">
            <span v-for="part in segments" :key="part.label" class="inline-flex items-center gap-1.5 text-xs">
              <span class="size-2 rounded-sm" :class="part.color" />{{ v(part.label) }}
              <b>{{ part.value }}</b>
            </span>
          </div>
        </div>
        <dl
          class="grid grid-cols-3 items-center gap-4 lg:grid-cols-5 lg:border-l lg:border-gray-200 lg:pl-5 lg:dark:border-dark-600"
        >
          <div v-for="[label, value] in metrics" :key="label">
            <dt class="muted">{{ v(label) }}</dt>
            <dd
              class="mt-1 text-lg font-semibold tracking-tight"
              :class="{ 'text-amber-600 dark:text-amber-400': label === 'queued' && s.queued }"
            >
              {{ value }}
            </dd>
          </div>
        </dl>
      </div>

      <div class="card overflow-hidden">
        <nav
          class="flex overflow-x-auto border-b border-gray-200 px-2 sm:px-4 dark:border-dark-600"
          :aria-label="v('title')"
        >
          <button
            v-for="item in tabs"
            :key="item"
            class="tab"
            :aria-pressed="tab === item"
            @click="tab = item"
          >
            {{ v(item)
            }}<span
              v-if="item === 'alerts' && count"
              class="ml-1 rounded bg-rose-100 px-1.5 py-0.5 text-xs text-rose-700"
              >{{ count }}</span
            >
          </button>
        </nav>
        <QualityPanel v-if="tab === 'assess.quality'" :initial="testID" :accounts="availability?.account" />
        <AlertPanel
          v-else-if="tab === 'alerts'"
          :snapshot="alerts"
          :error="alertError"
          @reload="refreshAlerts"
        />
        <template v-else-if="data">
          <div class="flex flex-wrap items-center justify-between gap-3 p-4">
            <div v-if="tab === 'requests'" class="flex flex-wrap items-center gap-3">
              <div class="inline-flex rounded-lg bg-gray-100 p-1 dark:bg-dark-900">
                <button v-for="k in modes" :key="k" class="mode" :aria-pressed="mode === k" @click="mode = k">
                  {{ v(k) }} {{ data[k].length }}
                </button>
              </div>
              <label class="inline-flex items-center gap-1.5 text-xs"
                ><input v-model="slow" type="checkbox" class="rounded text-primary-600" />{{
                  v('slow')
                }}</label
              >
            </div>
            <p v-else class="muted max-w-xl">{{ v(tab === 'accounts' ? 'byQuality' : 'groupHint') }}</p>
            <input
              v-model.trim="search"
              type="search"
              :aria-label="placeholder"
              :placeholder="placeholder"
              class="input sm:!w-72"
            />
          </div>
          <div v-if="!total" class="px-5 py-14 text-center text-sm text-gray-500">
            {{ v(tab === 'requests' && mode === 'live' && !data.live.length ? 'idle' : 'empty') }}
          </div>
          <div v-else class="overflow-x-auto">
            <table v-if="tab === 'requests'">
              <thead>
                <tr>
                  <th
                    v-for="k in [
                      'model',
                      'group',
                      'user',
                      'account',
                      mode === 'live' ? 'stage' : 'status',
                      'elapsed',
                      'detail'
                    ]"
                    :key="k"
                  >
                    {{ v(k) }}
                  </th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="d in slice(requests)" :key="d.id">
                  <td>
                    <button class="text-left font-medium hover:text-primary-600" @click="selected = d">
                      {{ d.model || '—' }}
                    </button>
                    <div class="mt-1 font-mono muted">
                      {{ clock(d.start) }} · {{ d.task ? 'Video' : d.stream ? 'SSE' : 'HTTP' }}
                    </div>
                  </td>
                  <td>{{ groupName(d.group) }}</td>
                  <td class="font-mono">{{ d.user ? '#' + d.user : '—' }} / #{{ d.key }}</td>
                  <td>
                    {{ accountName(d.account) }}
                    <div v-if="d.switches" class="mt-1 text-xs text-amber-600">
                      {{ v('switches') }} {{ d.switches }}
                    </div>
                  </td>
                  <td>
                    <span class="status" :class="tone(d)">{{ stage(d) }}</span>
                  </td>
                  <td>
                    <span :class="{ 'text-rose-600 dark:text-rose-400': elapsed(d) >= 30000 }">{{
                      duration(elapsed(d))
                    }}</span>
                    <div class="mt-1 h-1 w-20 overflow-hidden rounded bg-gray-100 dark:bg-dark-600">
                      <div
                        class="h-full"
                        :class="elapsed(d) >= 30000 ? 'bg-rose-500' : 'bg-primary-500'"
                        :style="{ width: Math.min(100, elapsed(d) / 300) + '%' }"
                      />
                    </div>
                  </td>
                  <td>
                    <button class="link" @click="selected = d">{{ v('detail') }}</button>
                  </td>
                </tr>
              </tbody>
            </table>
            <table v-else-if="tab === 'accounts'">
              <thead>
                <tr>
                  <th
                    v-for="k in [
                      'account',
                      'availability',
                      'inFlight',
                      'hits',
                      'firstRate',
                      'won',
                      'switched',
                      'upstream429',
                      'auth',
                      'server',
                      'streak',
                      'mean',
                      'p95'
                    ]"
                    :key="k"
                  >
                    {{ v(k) }}
                  </th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="{ id, a } in slice(accounts)" :key="id">
                  <td>
                    <strong>{{ accountName(id) }}</strong>
                    <div class="muted">#{{ id }}</div>
                    <button
                      v-if="availability?.account[id]?.platform === 'openai'"
                      class="link text-xs"
                      @click="compareAccount(id)"
                    >
                      {{ v('assess.compare') }}
                    </button>
                  </td>
                  <td>
                    <span class="status" :class="availability?.account[id]?.is_available ? 'good' : 'warn'">{{
                      availability?.account[id]
                        ? v(
                            availability.account[id].is_available
                              ? 'available'
                              : availability.account[id].is_rate_limited
                                ? 'throttled'
                                : 'unavailable'
                          )
                        : '—'
                    }}</span>
                  </td>
                  <td>{{ a.live }}</td>
                  <td>{{ a.total }}</td>
                  <td>{{ rate(a.first_ok, a.first) }}</td>
                  <td>{{ a.ok }}</td>
                  <td>{{ a.switched }}</td>
                  <td>{{ a.limited }}</td>
                  <td>{{ a.auth }}</td>
                  <td>{{ a.server }}</td>
                  <td :class="{ 'text-rose-600 font-semibold': a.streak }">{{ a.streak }}</td>
                  <td>{{ duration(a.ttft_mean) }}</td>
                  <td>{{ duration(a.ttft_p95) }}</td>
                </tr>
              </tbody>
            </table>
            <table v-else>
              <thead>
                <tr>
                  <th
                    v-for="k in [
                      'group',
                      'capacity',
                      'inFlight',
                      'queued',
                      'rejected',
                      'total',
                      'final',
                      'switch',
                      'upstream429',
                      'p95',
                      'usage',
                      'tokens'
                    ]"
                    :key="k"
                  >
                    {{ v(k) }}
                  </th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="id in slice(groups)" :key="id">
                  <td>
                    <button class="link" :title="v('focus')" @click="focus(id)">{{ groupName(id) }} ↗</button>
                    <div class="muted">#{{ id }}</div>
                  </td>
                  <td>
                    {{
                      availability?.group[id]
                        ? availability.group[id].available_count +
                          ' / ' +
                          availability.group[id].total_accounts
                        : '—'
                    }}
                  </td>
                  <td>{{ data.groups[id]?.live ?? 0 }}</td>
                  <td>{{ data.groups[id]?.queued ?? 0 }}</td>
                  <td>{{ data.groups[id]?.rejected ?? 0 }}</td>
                  <td>{{ data.groups[id]?.total ?? 0 }}</td>
                  <td>{{ data.groups[id] ? rate(data.groups[id].ok, data.groups[id].total) : '—' }}</td>
                  <td>{{ data.groups[id]?.switched ?? 0 }}</td>
                  <td>{{ data.groups[id]?.limited ?? 0 }}</td>
                  <td>{{ duration(data.groups[id]?.ttft_p95) }}</td>
                  <td>{{ usage[id] ? '$' + usage[id].actual_cost.toFixed(4) : '—' }}</td>
                  <td>{{ usage[id]?.total_tokens.toLocaleString() ?? '—' }}</td>
                </tr>
              </tbody>
            </table>
          </div>
          <Pagination v-if="total > 10" v-model:page="page" v-model:page-size="size" :total="total" />
          <p class="muted px-4 py-3">{{ v(tab === 'requests' ? 'coverage' : 'sample') }}</p>
        </template>
      </div>
    </section>
    <BaseDialog :show="!!selected" :title="v('details')" @close="selected = undefined">
      <template v-if="detail">
        <dl class="grid grid-cols-2 gap-4 text-sm">
          <div
            v-for="[label, value] in fields(detail)"
            :key="label"
            :class="{ 'col-span-2': label === 'clientId' || label === 'taskId' }"
          >
            <dt class="muted">{{ v(label) }}</dt>
            <dd class="mt-1 break-all font-medium">{{ value }}</dd>
          </div>
        </dl>
        <div v-if="detail.attempts?.length" class="mt-5 border-t border-gray-200 pt-4 dark:border-dark-600">
          <div class="muted">{{ v('attempts') }}</div>
          <ol>
            <li v-for="(a, i) in detail.attempts" :key="i" class="mt-2 flex justify-between gap-3 text-sm">
              <span>{{ i + 1 }} · {{ accountName(a.account) }}</span
              ><span :class="{ 'text-rose-600': a.status }">{{
                a.status
                  ? a.status > 0
                    ? 'HTTP ' + a.status
                    : v('err')
                  : a.account === detail.account
                    ? stage(detail)
                    : '—'
              }}</span>
            </li>
          </ol>
          <p v-if="detail.truncated" class="muted">{{ v('more') }}</p>
        </div>
      </template>
    </BaseDialog>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, ref, shallowRef, watch, onMounted, onUnmounted } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import Pagination from '@/components/common/Pagination.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { getAccountAvailabilityStats, type OpsAccountAvailabilityStatsResponse } from '@/api/admin/ops'
import { getGroupStats } from '@/api/admin/dashboard'
import type { GroupStat } from '@/types'
import { getReport, getAlerts, rate, duration, clock, type Row, type Report, type Alerts } from './api'
import AlertPanel from './AlertPanel.vue'
import QualityPanel from './quality/QualityPanel.vue'

const { t, te } = useI18n()
const v = (k: string) => t('traffic.' + k)
const testID = ref(0)
const tabs = ['requests', 'accounts', 'groups', 'alerts', 'assess.quality'] as const
const modes = ['live', 'recent'] as const
const tab = ref<(typeof tabs)[number]>('requests')
const mode = ref<(typeof modes)[number]>('live')
const auto = ref(true),
  slow = ref(false),
  loading = ref(false),
  error = ref(false),
  partial = ref(false),
  alertError = ref(false)
const minutes = ref(5),
  group = ref(0),
  page = ref(1),
  size = ref(20),
  search = ref('')
const data = shallowRef<Report>(),
  availability = shallowRef<OpsAccountAvailabilityStatsResponse>(),
  alerts = shallowRef<Alerts>()
const usage = shallowRef<Record<number, GroupStat>>({})
const selected = ref<Row>()
const detail = computed(
  () =>
    selected.value &&
    ([...(data.value?.live ?? []), ...(data.value?.recent ?? [])].find((x) => x.id === selected.value?.id) ??
      selected.value)
)
const s = computed(() => data.value?.summary)
const count = computed(() => Object.keys(alerts.value?.state.active ?? {}).length)
const metrics = computed(() =>
  s.value
    ? [
        ['inFlight', String(s.value.live)],
        ['queued', String(s.value.queued)],
        ['final', rate(s.value.ok, s.value.total)],
        ['switchRate', rate(s.value.switched, s.value.total)],
        ['p95', duration(s.value.ttft_p95)]
      ]
    : []
)
const segments = computed(() =>
  s.value
    ? [
        { label: 'first', value: s.value.first_ok, color: 'bg-emerald-500' },
        { label: 'recovered', value: s.value.ok - s.value.first_ok, color: 'bg-amber-400' },
        { label: 'failed', value: s.value.total - s.value.ok, color: 'bg-rose-500' }
      ]
    : []
)
const accountName = (id: number) => (id ? availability.value?.account[id]?.account_name || '#' + id : '—')
const groupName = (id: number) =>
  availability.value?.group[id]?.group_name || usage.value[id]?.group_name || '#' + id
const groupIDs = computed(() =>
  [
    ...new Set([
      group.value,
      ...Object.keys(data.value?.groups ?? {}).map(Number),
      ...Object.keys(usage.value).map(Number),
      ...Object.keys(availability.value?.group ?? {}).map(Number)
    ])
  ]
    .filter((id) => id > 0)
    .sort((a, b) => a - b)
)
const elapsed = (d: Row) => Math.max(0, (d.end || data.value?.now || d.start) - d.start)
const tone = (d: Row) =>
  d.status ? (d.status >= 400 ? 'bad' : 'good') : d.stage === 'queued' ? 'warn' : 'running'
function stage(d: Row) {
  if (d.status) return 'HTTP ' + d.status
  if (d.task && te('videoTasks.' + d.stage)) return t('videoTasks.' + d.stage)
  return d.stage && te('traffic.' + d.stage) ? v(d.stage) : v('unknown')
}
function fields(d: Row): [string, string][] {
  return [
    ['model', d.model || '—'],
    ['group', groupName(d.group)],
    ['account', accountName(d.account)],
    ['user', (d.user ? '#' + d.user : '—') + ' / #' + d.key],
    ['stage', stage(d)],
    ['elapsed', duration(elapsed(d))],
    ['start', new Date(d.start).toLocaleString()],
    ['type', d.stream ? v('stream') : v('normal')],
    ['clientId', d.request || '—'],
    ['taskId', d.task || '—']
  ]
}
const placeholder = computed(() =>
  v(tab.value === 'accounts' ? 'accountSearch' : tab.value === 'groups' ? 'groupSearch' : 'search')
)
const matches = (...items: unknown[]) =>
  !search.value || items.join(' ').toLowerCase().includes(search.value.toLowerCase())
const requests = computed(() =>
  (data.value?.[mode.value] ?? []).filter(
    (d) =>
      (!slow.value || elapsed(d) >= 30000) &&
      matches(
        d.model,
        d.user,
        d.key,
        d.request,
        d.task,
        accountName(d.account),
        d.account,
        groupName(d.group)
      )
  )
)
const accounts = computed(() =>
  Object.entries(data.value?.accounts ?? {})
    .map(([id, a]) => ({ id: Number(id), a }))
    .filter((x) => matches(x.id, accountName(x.id)))
    .sort(
      (x, y) => y.a.streak - x.a.streak || y.a.switched - x.a.switched || y.a.total - x.a.total || x.id - y.id
    )
)
const groups = computed(() =>
  groupIDs.value
    .filter((id) => (!group.value || group.value === id) && matches(id, groupName(id)))
    .sort((a, b) => (data.value?.groups[b]?.total ?? 0) - (data.value?.groups[a]?.total ?? 0))
)
const total = computed(() =>
  tab.value === 'groups'
    ? groups.value.length
    : tab.value === 'accounts'
      ? accounts.value.length
      : requests.value.length
)
const slice = <T,>(list: T[]) => list.slice((page.value - 1) * size.value, page.value * size.value)
function compareAccount(id: number) {
  testID.value = id
  tab.value = 'assess.quality'
}
function focus(id: number) {
  group.value = id
  mode.value = 'live'
  slow.value = false
  tab.value = 'requests'
}
watch(tab, () => {
  search.value = ''
  if (tab.value === 'alerts') void refreshAlerts()
})
watch([tab, mode, slow, search, size], () => {
  page.value = 1
})
watch(total, (n) => {
  page.value = Math.min(page.value, Math.max(1, Math.ceil(n / size.value)))
})
let version = 0,
  alertVersion = 0,
  metaBusy = false,
  lastMeta = 0,
  lastAlerts = 0
async function refreshMeta() {
  if (metaBusy) return
  metaBusy = true
  const now = new Date()
  const day = [
    now.getFullYear(),
    String(now.getMonth() + 1).padStart(2, '0'),
    String(now.getDate()).padStart(2, '0')
  ].join('-')
  const [a, g] = await Promise.allSettled([
    getAccountAvailabilityStats(),
    getGroupStats({ start_date: day, end_date: day })
  ])
  availability.value = a.status === 'fulfilled' ? a.value : undefined
  usage.value =
    g.status === 'fulfilled'
      ? Object.fromEntries((g.value.groups ?? []).map((item) => [item.group_id, item]))
      : {}
  partial.value = a.status === 'rejected' || g.status === 'rejected'
  lastMeta = Date.now()
  metaBusy = false
}
async function refreshAlerts() {
  const current = ++alertVersion
  try {
    const result = await getAlerts()
    if (current === alertVersion) {
      alerts.value = result
      alertError.value = false
    }
  } catch {
    if (current === alertVersion) alertError.value = true
  } finally {
    lastAlerts = Date.now()
  }
}
async function refresh(force = false) {
  if (loading.value && !force) return
  const current = ++version
  loading.value = true
  if (force || Date.now() - lastMeta >= 60000) void refreshMeta()
  if (force || Date.now() - lastAlerts >= 15000) void refreshAlerts()
  try {
    const report = await getReport(minutes.value, group.value)
    if (current === version) {
      data.value = report
      error.value = false
    }
  } catch {
    if (current === version) error.value = true
  } finally {
    if (current === version) loading.value = false
  }
}
watch([minutes, group], () => {
  page.value = 1
  data.value = undefined
  void refresh(true)
})
let timer: ReturnType<typeof setInterval>
onMounted(() => {
  void refresh(true)
  timer = setInterval(() => {
    if (tab.value !== 'assess.quality' && auto.value && !document.hidden) void refresh()
  }, 3000)
})
onUnmounted(() => clearInterval(timer))
</script>

<style scoped>
.traffic {
  @apply tabular-nums text-gray-800 dark:text-dark-100;
}
.muted {
  @apply text-xs font-normal text-gray-500 dark:text-gray-400;
}
.notice {
  @apply rounded-lg bg-amber-50 px-4 py-3 text-sm dark:bg-amber-950/40;
}
.tab {
  @apply whitespace-nowrap border-b-2 border-transparent px-3 py-3 text-sm font-medium text-gray-500 hover:text-primary-600 dark:text-dark-300;
}
.tab[aria-pressed='true'] {
  @apply border-primary-600 text-primary-700 dark:text-primary-400;
}
.mode {
  @apply rounded-md px-3 py-1.5 text-xs font-medium text-gray-500 dark:text-dark-300;
}
.mode[aria-pressed='true'] {
  @apply bg-white text-gray-900 shadow-sm dark:bg-dark-700 dark:text-white;
}
table {
  @apply w-full whitespace-nowrap text-left text-sm;
}
th,
td {
  @apply px-4 py-3;
}
th {
  @apply bg-gray-50 text-xs font-medium text-gray-500 dark:bg-dark-900 dark:text-gray-400;
}
tbody tr {
  @apply border-b border-gray-100 hover:bg-gray-50 dark:border-dark-700 dark:hover:bg-dark-700;
}
.link {
  @apply font-medium text-primary-700 hover:underline dark:text-primary-400;
}
.status {
  @apply inline-flex items-center gap-1.5 text-xs font-medium;
}
.status::before {
  content: '';
  @apply size-1.5 rounded-full bg-current;
}
.good {
  @apply text-emerald-700 dark:text-emerald-400;
}
.warn {
  @apply text-amber-700 dark:text-amber-400;
}
.bad {
  @apply text-rose-700 dark:text-rose-400;
}
.running {
  @apply text-sky-700 dark:text-sky-400;
}
</style>
