<template>
  <section aria-live="polite" class="verdict rounded-xl border-l-4 px-4 py-3" :class="point.state">
    <div class="flex flex-wrap items-baseline gap-x-3 gap-y-1">
      <h3 class="text-lg font-semibold">#{{ point.account }} · {{ q(point.state) }}</h3>
      <span class="text-sm font-medium"
        >{{ q('lastScore') }} {{ valid ? point.correct + ' / ' + valid : '—' }}</span
      >
      <span v-if="point.eligible && point.baseline != null" class="text-sm">
        {{ q('refScore') }} {{ point.baseline }} / {{ questions }} · {{ q('baselineDiff') }}
        {{ point.correct > point.baseline ? '+' : '' }}{{ point.correct - point.baseline }}
      </span>
    </div>
    <div class="mt-1 space-y-1 text-sm leading-6">
      <p v-if="!point.eligible">
        <span v-if="point.timeouts">{{ q('timeouts', point.timeouts) }} · </span>
        <span v-if="point.missing > point.timeouts"
          >{{ q('missingCount', point.missing - point.timeouts) }} ·
        </span>
        <span v-if="point.format">{{ q('formatCount', point.format) }} · </span>
        {{ q('noMatch') }}
      </p>
      <template v-else>
        <p v-if="point.baseline == null">{{ q('insufficient', point.count + 1) }}</p>
        <p v-else>
          {{ q('priorCount', point.count) }} ·
          <span v-if="point.state === 'repeat' && point.since"
            >{{ q('firstDrop') }} {{ new Date(point.since).toLocaleString() }} ·
          </span>
          {{ q(point.state + 'Hint') }}
        </p>
        <p v-if="point.state === 'low' && point.baseline == null">{{ q('checkAgain') }}</p>
      </template>
      <p v-if="losses.length">{{ q('loss') }} · {{ losses.join(' / ') }}</p>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { TrendPoint } from './api'
const props = defineProps<{ point: TrendPoint; questions: number }>()
const { t } = useI18n()
const q = (key: string, n = 0) => t('traffic.assess.' + key, { n })
const valid = computed(() => props.questions - props.point.missing - props.point.format)
const losses = computed(() => Object.entries(props.point.mistakes).map(([key, n]) => q(key) + ' × ' + n))
</script>

<style scoped>
.verdict {
  @apply border-gray-400 bg-gray-50 text-gray-800 dark:bg-dark-800 dark:text-gray-200;
}
.steady {
  @apply border-emerald-500 bg-emerald-50 text-emerald-900 dark:bg-emerald-900/30 dark:text-emerald-200;
}
.low,
.retest,
.partial {
  @apply border-amber-500 bg-amber-50 text-amber-900 dark:bg-amber-900/30 dark:text-amber-200;
}
.repeat {
  @apply border-rose-500 bg-rose-50 text-rose-900 dark:bg-rose-900/30 dark:text-rose-200;
}
</style>
