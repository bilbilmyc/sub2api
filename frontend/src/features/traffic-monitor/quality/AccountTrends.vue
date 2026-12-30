<template>
  <section class="space-y-4" :aria-label="q('trends')">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="inline-flex rounded-lg bg-gray-100 p-1 dark:bg-dark-900">
        <button
          v-for="m in modes"
          :key="m"
          type="button"
          class="mode"
          :aria-pressed="m === mode"
          @click="mode = m"
        >
          {{ q(m === 'screen' ? 'shortMode' : 'longMode') }}
        </button>
      </div>
      <div class="flex w-full flex-wrap items-center gap-2 sm:w-auto">
        <select v-model="filter" class="input !w-auto" :aria-label="q('filter')">
          <option v-for="v in ['viewAll', 'attn', 'partial', 'untested']" :key="v" :value="v">
            {{ q(v) }}
          </option>
        </select>
        <input
          v-model.trim="search"
          class="input min-w-0 flex-1 sm:!w-56"
          :placeholder="q('search')"
          type="search"
          :aria-label="q('search')"
        />
      </div>
    </div>
    <p v-if="busy" class="muted" aria-live="polite">{{ q('loadingTrend') }}</p>
    <p v-else-if="failed" class="text-sm text-rose-600 dark:text-rose-300" role="alert">
      {{ q('trendError') }}
    </p>
    <template v-else-if="data">
      <div class="flex flex-wrap items-center gap-x-5 gap-y-1 text-sm">
        <span class="font-semibold">{{ q('tested', rows.length - untested) }}</span>
        <span :class="flagged ? 'font-semibold text-amber-700 dark:text-amber-300' : ''"
          >{{ q('attn') }} {{ flagged }}</span
        >
        <span class="muted">{{ q('untested') }} {{ untested }}</span>
      </div>
      <div class="overflow-hidden rounded-xl border border-gray-200 dark:border-dark-700">
        <div class="row head" aria-hidden="true">
          <span>{{ t('traffic.account') }}</span><span>{{ q('recent') }}</span
          ><span>{{ q('lastScore') }}</span
          ><span>{{ q('refScore') }}</span
          ><span>{{ q('status') }}</span
          ><span></span>
        </div>
        <div v-if="!matching.length" class="muted p-8 text-center">
          {{ q(rows.length ? 'nothing' : 'noPoints') }}
        </div>
        <article
          v-for="row in matching.slice(0, limit)"
          :key="row.id"
          class="border-t first:border-none dark:border-dark-700"
        >
          <div class="row">
            <div class="min-w-0">
              <h4 class="truncate font-semibold" :title="row.name">{{ row.name || '#' + row.id }}</h4>
              <p class="muted">
                <span v-if="row.name">#{{ row.id }} </span>
                <span v-if="row.latest">{{
                  row.latest.proxy ? q('proxy') + ' #' + row.latest.proxy : q('direct')
                }}</span>
              </p>
            </div>
            <div class="spark" :title="q('spark')">
              <div
                v-if="row.latest"
                class="relative flex h-9 items-end gap-1 border-b border-gray-200 dark:border-dark-700"
              >
                <div
                  v-for="p in row.points.slice().reverse()"
                  :key="p.id"
                  class="bar"
                  :class="p.state"
                  :style="{
                    height: p.eligible ? Math.max(8, (100 * p.correct) / data.questions) + '%' : '8px'
                  }"
                  :title="stamp(p.at) + ' · ' + score(p)"
                ></div>
                <span
                  v-if="row.latest.baseline !== null"
                  class="guide"
                  :style="{ bottom: (100 * row.latest.baseline) / data.questions + '%' }"
                />
              </div>
              <p v-else class="muted">—</p>
            </div>
            <div class="text-sm tabular-nums">
              <span class="muted lg:hidden">{{ q('lastScore') }} </span>
              <b>{{ row.latest ? score(row.latest) : '—' }}</b>
              <p v-if="row.latest" class="muted">{{ stamp(row.latest.at) }}</p>
            </div>
            <div class="text-sm tabular-nums">
              <span class="muted lg:hidden">{{ q('refScore') }} </span>
              <span v-if="row.latest?.baseline != null">{{ row.latest.baseline }} / {{ data.questions }}</span
              ><span v-else>—</span>
              <p
                v-if="row.latest?.eligible && row.latest.baseline != null"
                :class="
                  row.latest.correct < row.latest.baseline ? 'text-amber-700 dark:text-amber-300' : 'muted'
                "
              >
                {{ q('baselineDiff') }} {{ signed(row.latest.correct - row.latest.baseline) }}
              </p>
              <p v-else-if="row.latest" class="muted">{{ q('priorCount', row.latest.count) }}</p>
            </div>
            <div>
              <span class="marker" :class="row.state">{{ q(row.state) }}</span>
            </div>
            <div class="flex flex-wrap items-center justify-end gap-3 text-sm">
              <button
                v-if="row.latest"
                class="link"
                :aria-expanded="opened === row.id"
                @click="opened = opened === row.id ? 0 : row.id"
              >
                {{ q('inspect') }}
              </button>
              <button class="link" @click="emit('choose', row.id, mode)">
                {{ q(row.latest ? 'recheck' : 'action') }}
              </button>
            </div>
          </div>
          <div
            v-if="opened === row.id && row.latest"
            class="space-y-2 bg-gray-50 px-4 py-3 text-xs dark:bg-dark-900"
          >
            <p class="muted">{{ q('reasonHint') }}</p>
            <div
              v-for="p in row.points"
              :key="p.id"
              class="flex flex-wrap items-center gap-x-4 gap-y-1 border-t border-gray-200 py-2 dark:border-dark-700"
            >
              <time>{{ stamp(p.at) }}</time>
              <strong>#{{ p.account }} · {{ score(p) }}</strong>
              <span class="marker" :class="p.state">{{ q(p.state) }}</span>
              <span v-if="p.peer"
                >{{ q('other') }} #{{ p.peer }} ·
                {{ p.peer_valid ? p.peer_correct + ' / ' + p.peer_valid : '—' }}</span
              >
              <span v-if="p.first_ms">{{ q('firstText') }} {{ seconds(p.first_ms) }}</span>
              <span v-if="p.slowest_task && p.slowest_ms"
                >{{ q('slowest') }} · {{ q(p.slowest_task) }} {{ seconds(p.slowest_ms) }}</span
              >
              <span v-if="p.missing > p.timeouts">{{ q('missingCount', p.missing - p.timeouts) }}</span>
              <span v-if="p.timeouts" class="text-amber-700 dark:text-amber-300"
                >{{ q('timeouts', p.timeouts) }} {{ p.timeout_task ? q(p.timeout_task) : '' }}</span
              >
              <span v-if="p.format">{{ q('formatCount', p.format) }}</span>
              <span v-if="!p.eligible" class="muted">{{ q('noMatch') }}</span>
              <span v-if="Object.keys(p.mistakes).length" class="text-amber-700 dark:text-amber-300">
                {{ q('loss') }} ·
                {{
                  Object.entries(p.mistakes)
                    .map(([k, n]) => q(k) + ' × ' + n)
                    .join(' / ')
                }}
              </span>
              <button v-if="sheets.has(p.id)" class="link ml-auto" @click="emit('sheet', p.id)">
                {{ q('openSheet') }}
              </button>
            </div>
          </div>
        </article>
        <button v-if="matching.length > limit" class="link w-full py-3 text-sm" @click="limit += 20">
          {{ q('showMore') }}
        </button>
      </div>
      <p class="muted">{{ q('coverageHint') }} {{ q('trackHint') }}</p>
      <details class="muted space-y-1">
        <summary class="cursor-pointer font-medium">{{ q('rulesLink') }}</summary>
        <p v-for="k in ['spark', 'rulesA', 'rulesB', 'rulesC']" :key="k">{{ q(k) }}</p>
      </details>
    </template>
  </section>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AccountAvailability } from '@/api/admin/ops'
import { readTrends, type Trends, type TrendMode, type Summary } from './api'

const props = defineProps<{
  accounts?: Record<number, AccountAvailability>
  history: Summary[]
  refreshKey: number
  initial: TrendMode
}>()
const emit = defineEmits<{ choose: [id: number, mode: TrendMode]; sheet: [id: string] }>()
const { t } = useI18n()
const q = (key: string, n = 0) => t('traffic.assess.' + key, { n })
const modes = ['screen', 'full'] as const
const mode = ref<TrendMode>(props.initial)
const search = ref(''),
  filter = ref('viewAll'),
  opened = ref(0),
  limit = ref(20)
const data = shallowRef<Trends>(),
  busy = ref(false),
  failed = ref(false)
const stamp = (ms: number) =>
  new Date(ms).toLocaleString([], {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false
  })
const signed = (n: number) => (n > 0 ? '+' : '') + n
const seconds = (ms: number) => (ms / 1000).toFixed(2) + ' s'
const score = (p: { correct: number; missing: number; format: number }) => {
  const denominator = (data.value?.questions ?? 0) - p.missing - p.format
  return denominator > 0 ? p.correct + ' / ' + denominator : '—'
}
const priority = { repeat: 0, retest: 1, low: 1, partial: 2, building: 3, steady: 4, untested: 5 }
const sheets = computed(
  () =>
    new Set(
      props.history
        .filter(
          (h) =>
            h.status === 'completed' &&
            h.total === (h.single ? 1 : 2) * (data.value?.questions ?? 0) &&
            h.version === data.value?.version
        )
        .map((h) => h.id)
    )
)
const rows = computed(() => {
  const series = data.value?.accounts ?? {}
  const ids = new Set(Object.keys(series).map(Number))
  for (const [key, a] of Object.entries(props.accounts ?? {}))
    if (a.platform === 'openai') ids.add(Number(key))
  return Array.from(ids, (id) => {
    const points = series[id] ?? []
    const latest = points[0]
    return {
      id,
      points,
      latest,
      name: props.accounts?.[id]?.account_name ?? '',
      state: latest?.state ?? ('untested' as const)
    }
  }).sort(
    (a, b) =>
      priority[a.state] - priority[b.state] || (b.latest?.at ?? 0) - (a.latest?.at ?? 0) || a.id - b.id
  )
})
const flagged = computed(() => rows.value.filter((r) => priority[r.state] < 2).length)
const untested = computed(() => rows.value.filter((r) => !r.latest).length)
const matching = computed(() =>
  rows.value.filter(
    (r) =>
      (filter.value === 'viewAll' ||
        r.state === filter.value ||
        (filter.value === 'attn' && priority[r.state] < 2)) &&
      (!search.value || (r.name + ' #' + r.id).toLowerCase().includes(search.value.toLowerCase()))
  )
)
watch([search, filter, mode], () => {
  limit.value = 20
  opened.value = 0
})
let revision = 0
watch(
  [mode, () => props.refreshKey],
  async () => {
    const key = ++revision
    failed.value = false
    busy.value = true
    try {
      const next = await readTrends(mode.value)
      if (key === revision) data.value = next
    } catch {
      if (key === revision) failed.value = true
    } finally {
      if (key === revision) busy.value = false
    }
  },
  { immediate: true }
)
onUnmounted(() => revision++)
</script>

<style scoped>
.row {
  @apply grid grid-cols-2 gap-3 px-4 py-4 text-sm items-center;
}
.head {
  @apply hidden bg-gray-50 py-2.5 text-xs text-gray-500 dark:bg-dark-900 dark:text-gray-400;
}
@screen lg {
  .row {
    grid-template-columns: minmax(125px, 1.35fr) minmax(110px, 1fr) 1fr 1fr 1fr minmax(110px, 1fr);
  }
  .head {
    display: grid;
  }
}
.muted {
  @apply text-xs leading-5 text-gray-500 dark:text-gray-400;
}
.mode {
  @apply px-3 py-1.5 text-sm rounded-md text-gray-500 dark:text-gray-400;
}
.mode[aria-pressed='true'] {
  @apply bg-white text-primary-700 shadow-sm dark:bg-dark-700 dark:text-primary-300;
}
.link {
  @apply text-primary-700 hover:underline dark:text-primary-300;
}
.marker {
  @apply inline-flex rounded px-2 py-1 text-xs font-medium bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300;
}
.marker.repeat {
  @apply bg-rose-100 text-rose-800 dark:bg-rose-900/40 dark:text-rose-200;
}
.marker.low,
.marker.retest,
.marker.partial {
  @apply bg-amber-100 text-amber-800 dark:bg-amber-900/40 dark:text-amber-200;
}
.marker.steady {
  @apply bg-emerald-50 text-emerald-800 dark:bg-emerald-900/40 dark:text-emerald-200;
}
.bar {
  @apply flex-1 max-w-3.5 min-w-1 rounded-t-sm bg-primary-500;
}
.bar.repeat,
.bar.low,
.bar.retest {
  @apply bg-amber-500;
}
.bar.partial {
  @apply rounded border border-gray-400 bg-transparent;
}
.guide {
  @apply absolute inset-x-0 border-t border-dashed border-gray-500 dark:border-gray-400;
}
</style>
