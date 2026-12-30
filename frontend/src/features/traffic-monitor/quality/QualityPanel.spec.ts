import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { beforeEach, expect, it, vi } from 'vitest'
import QualityPanel from './QualityPanel.vue'
import traffic from '../zh'
import {
  readTrends,
  type Trends,
  type TrendPoint,
  readQuality,
  startQuality,
  readQuestion,
  type Snapshot,
  type Summary,
  type Attempt
} from './api'

vi.mock('./api', async (original) => ({
  ...(await original<typeof import('./api')>()),
  readQuality: vi.fn(),
  readTrends: vi.fn(),
  startQuality: vi.fn(),
  readQuestion: vi.fn(),
  stopQuality: vi.fn()
}))
vi.mock('@/components/common/BaseDialog.vue', () => ({
  default: {
    props: ['show'],
    template: '<div v-if="show" class="confirm"><slot/><slot name="footer"/></div>'
  }
}))
const s = {
  id: 'test',
  accounts: [35, 18],
  status: 'completed',
  proxies: [5, 6],
  total: 12,
  done: 12,
  paired: 6,
  correct: [6, 5],
  only: [1, 0],
  formats: [0, 0],
  started: Date.now(),
  valid: 6,
  version: 'v2.1'
} as Summary
const snap: Snapshot = {
  model: 'gpt-6.3-astra',
  effort: 'high',
  active: '',
  version: 'v2.1',
  selected: null,
  history: []
}
function render() {
  return mount(QualityPanel, {
    props: { initial: 35 },
    global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { traffic } } })] }
  })
}
beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(readQuality).mockResolvedValue(snap)
})
it('requires distinct IDs and explicit approval of the upstream call count', async () => {
  vi.mocked(startQuality).mockResolvedValue(s)
  const w = render()
  try {
    await flushPromises()
    expect(w.get('form button').attributes('disabled')).toBeDefined()
    await w.findAll('input')[1].setValue(35)
    expect(w.get('form button').attributes('disabled')).toBeDefined()
    await w.findAll('input')[1].setValue(18)
    await w.get('form').trigger('submit')
    expect(w.get('.confirm').text()).toContain('12 次')
    expect(startQuality).not.toHaveBeenCalled()
    await w.get('.confirm .btn-primary').trigger('click')
    await flushPromises()
    expect(startQuality).toHaveBeenCalledWith({
      candidate: 35,
      control: 18,
      prior: '',
      mode: 'screen',
      confirm_calls: 12
    })
  } finally {
    w.unmount()
  }
})
it('shows different paths, changed outcomes and escaped answers, extends only with consent', async () => {
  const a = {
    grade: 'pass',
    status: 'completed',
    answer: '<img src=x onerror=alert(1)>',
    account: 35,
    input: 121,
    output: 50,
    first_ms: 450,
    reasoning: 30
  } as Attempt
  vi.mocked(readQuality).mockResolvedValue({
    ...snap,
    history: [s],
    selected: {
      summary: s,
      pairs: [{ family: 'cache', variant: 0, sides: [a, { ...a, account: 18, grade: 'wrong' }] }]
    }
  })
  vi.mocked(readQuestion).mockResolvedValue({ prompt: 'hidden prompt', reference: 'legal answer' })
  const w = render()
  try {
    await flushPromises()
    expect(w.text()).toContain('代理路径不同')
    expect(w.text()).toContain('6 / 6')
    expect(w.text()).toContain('5 / 6')
    await w.get('button[aria-label*="代码反例"]').trigger('click')
    await flushPromises()
    expect(w.get('.confirm').text()).toContain('legal answer')
    expect(w.find('.confirm img').exists()).toBe(false)
    expect(startQuality).not.toHaveBeenCalled()
  } finally {
    w.unmount()
  }
})

const trial: TrendPoint = {
  id: 'test',
  at: Date.now(),
  account: 35,
  peer: 18,
  proxy: 5,
  peer_correct: 6,
  peer_valid: 6,
  correct: 3,
  baseline: 5.5,
  count: 4,
  missing: 0,
  format: 0,
  timeouts: 0,
  eligible: true,
  state: 'retest',
  mistakes: { ledger: 2, evidence: 1 }
}
const trends: Trends = {
  version: s.version,
  model: snap.model,
  effort: snap.effort,
  questions: 6,
  accounts: {
    35: [trial],
    18: [{ ...trial, peer: 35, account: 18, correct: 6, peer_correct: 3, state: 'steady', mistakes: {} }]
  }
}
it('shows past losses and opens the original sheet without starting a new comparison', async () => {
  vi.mocked(readTrends).mockResolvedValue(trends)
  vi.mocked(readQuality).mockResolvedValue({ ...snap, history: [s], selected: { summary: s, pairs: [] } })
  const w = render()
  try {
    await flushPromises()
    await w.findAll('.view')[1].trigger('click')
    await flushPromises()
    expect(readTrends).toHaveBeenCalledWith('screen')
    const first = w.get('article')
    expect(first.text()).toContain('建议复测')
    expect(first.text()).toContain('5.5 / 6')
    await first.get('button[aria-expanded]').trigger('click')
    expect(first.text()).toContain('账本重建 × 2')
    await first.get('button.ml-auto').trigger('click')
    await flushPromises()
    expect(readQuality).toHaveBeenLastCalledWith('test')
    expect(startQuality).not.toHaveBeenCalled()
  } finally {
    w.unmount()
  }
})
it('isolates modes and only prefills a retest after filtering by account', async () => {
  vi.mocked(readTrends)
    .mockResolvedValueOnce(trends)
    .mockResolvedValue({
      ...trends,
      questions: 18,
      accounts: {
        35: [
          {
            ...trial,
            baseline: null,
            correct: 16,
            missing: 1,
            timeouts: 1,
            state: 'partial',
            eligible: false
          }
        ]
      }
    })
  const w = render()
  try {
    await w.findAll('.view')[1].trigger('click')
    await flushPromises()
    await w.get('input[type=search]').setValue('18')
    expect(w.findAll('article')).toHaveLength(1)
    await w.get('input[type=search]').setValue('')
    await w.findAll('.mode')[1].trigger('click')
    await flushPromises()
    expect(readTrends).toHaveBeenLastCalledWith('full')
    expect(w.get('article').text()).toContain('16 / 17')
    await w.get('article button[aria-expanded]').trigger('click')
    expect(w.get('article').text()).toContain('超时 1 题')
    await w.findAll('article button.link')[1].trigger('click')
    expect((w.get('form input').element as HTMLInputElement).value).toBe('35')
    expect((w.get('form select').element as HTMLSelectElement).value).toBe('full')
    expect(w.get('form button').attributes('disabled')).toBeDefined()
    expect(startQuality).not.toHaveBeenCalled()
  } finally {
    w.unmount()
  }
})
