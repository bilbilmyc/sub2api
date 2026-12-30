import { mount, flushPromises } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { describe, expect, it, vi, beforeEach } from 'vitest'
import TrafficMonitor from './TrafficMonitor.vue'
import traffic from './zh'
import videoTasks from '@/i18n/locales/zh/videoTasks'
import { getAlerts, getReport, saveRules, saveBot, testBot, type Alerts, type Report } from './api'

vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
vi.mock('@/components/common/Pagination.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/api/admin/ops', () => ({
  getAccountAvailabilityStats: async () => ({
    enabled: true,
    group: { 14: { group_name: '渠道甲', available_count: 3, total_accounts: 5 } },
    account: { 9: { account_name: 'Alpha', is_available: true } }
  })
}))
vi.mock('@/api/admin/dashboard', () => ({
  getGroupStats: async () => ({ groups: [{ group_id: 14, actual_cost: 12.308, total_tokens: 8012 }] })
}))
vi.mock('./api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('./api')>()),
  getReport: vi.fn(),
  getAlerts: vi.fn(),
  saveRules: vi.fn(),
  saveBot: vi.fn(),
  deleteBot: vi.fn(),
  testBot: vi.fn()
}))

const stats = {
  rejected: 1,
  total: 50,
  ok: 49,
  first: 50,
  first_ok: 47,
  switched: 2,
  limited: 2,
  auth: 0,
  server: 1,
  live: 1,
  queued: 1,
  streak: 0,
  ttft_p95: 500,
  ttft_mean: 350
}
const one = {
  id: 'test',
  request: 'request-01',
  model: 'gpt-model',
  user: 10,
  account: 9,
  key: 74,
  start: 15000,
  group: 14,
  stage: 'writing',
  switches: 1,
  stream: true,
  attempts: [{ account: 3, status: 429 }, { account: 9 }]
}
const data: Report = {
  now: 60000,
  summary: stats,
  dropped: 0,
  limited: false,
  accounts: { 9: stats },
  groups: { 14: stats },
  live: [
    one,
    {
      ...one,
      id: 'task',
      task: 'vt_42',
      model: 'test-model',
      stage: 'queued',
      start: 48000,
      key: 98,
      account: 0
    }
  ],
  recent: [{ ...one, id: 'ended', end: 56000, status: 200 }]
}
const alertData: Alerts = {
  now: 60000,
  configured: false,
  editable: true,
  binding_error: false,
  rules: {
    full: true,
    notify: false,
    minimum: 50,
    success: 95,
    limit: 10,
    switch: 20,
    offline: true,
    streak: 5,
    queue: 120,
    mute_until: 0
  },
  state: { checked: 55000, active: {}, history: [] }
}
function page() {
  const i18n = createI18n({ legacy: false, locale: 'zh', messages: { zh: { traffic, videoTasks } } })
  return mount(TrafficMonitor, {
    global: {
      plugins: [i18n],
      stubs: { Icon: true, BaseDialog: { props: ['show'], template: '<aside v-if="show"><slot/></aside>' } }
    }
  })
}
beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(getReport).mockResolvedValue(data)
  vi.mocked(getAlerts).mockResolvedValue(structuredClone(alertData))
  vi.mocked(saveRules).mockImplementation(async (input) => input)
})
describe('traffic dashboard', () => {
  it('shows slow requests, selection history and separate video queue', async () => {
    const w = page()
    try {
      await flushPromises()
      expect(w.text()).toContain('98.0%')
      expect(w.findAll('tbody tr')).toHaveLength(2)
      expect(w.text()).toContain('排队中')
      await w.get('input[type=search]').setValue('Alpha')
      expect(w.findAll('tbody tr')).toHaveLength(1)
      await w.get('td .link').trigger('click')
      expect(w.get('aside').text()).toContain('HTTP 429')
      await w.get('input[type=search]').setValue('')
      await w.findAll('input[type=checkbox]')[1].setValue(true)
      expect(w.findAll('tbody tr')).toHaveLength(1)
      await w.findAll('.mode')[1].trigger('click')
      expect(w.get('tbody').text()).toContain('HTTP 200')
    } finally {
      w.unmount()
    }
  })
  it('reads settled usage and drills down by group', async () => {
    const w = page()
    try {
      await flushPromises()
      await w.findAll('.tab')[1].trigger('click')
      expect(w.get('tbody').text()).toContain('94.0%')
      await w.findAll('.tab')[2].trigger('click')
      expect(w.get('tbody').text()).toContain('$12.3080')
      await w.get('tbody button').trigger('click')
      await flushPromises()
      expect(getReport).toHaveBeenCalledWith(5, 14)
      expect(w.findAll('.tab')[0].attributes('aria-pressed')).toBe('true')
      await w.findAll('select')[0].setValue(15)
      expect(getReport).toHaveBeenCalledWith(15, 14)
    } finally {
      w.unmount()
    }
  })
  it('retains a saved confirmation across refresh and does not enable an absent bot', async () => {
    const w = page()
    try {
      await flushPromises()
      await w.findAll('.tab')[3].trigger('click')
      await flushPromises()
      expect(w.get('form .check input[disabled]').exists()).toBe(true)
      await w.get('form input[type=number]').setValue('44')
      const next = { ...alertData, rules: { ...alertData.rules, minimum: 44 } }
      vi.mocked(getAlerts).mockResolvedValueOnce(next)
      await w.findAll('form').at(-1)!.trigger('submit')
      await flushPromises()
      expect(saveRules).toHaveBeenCalledWith(next.rules)
      expect(w.text()).toContain('已保存告警规则')
      await w.get('form button[type=button]').trigger('click')
      expect(saveRules).toHaveBeenCalledWith({ ...next.rules, mute_until: 3660000 })
    } finally {
      w.unmount()
    }
  })
  it('binds without sending or enabling notifications, and clears sensitive fields', async () => {
    const w = page()
    try {
      await flushPromises()
      await w.findAll('.tab')[3].trigger('click')
      await flushPromises()
      const fields = w.findAll('input[type=password]')
      expect(fields).toHaveLength(2)
      await fields[0].setValue('https://open.feishu.cn/open-apis/bot/v2/hook/unit-test-fake-only')
      await fields[1].setValue('unit-test-secret')
      vi.mocked(getAlerts).mockResolvedValueOnce({ ...alertData, configured: true })
      await w.get('form').trigger('submit')
      await flushPromises()
      expect(saveBot).toHaveBeenCalledTimes(1)
      expect(testBot).not.toHaveBeenCalled()
      expect(saveRules).not.toHaveBeenCalled()
      expect(w.text()).toContain('发送测试消息')
      expect(w.html()).not.toContain('unit-test-secret')
      expect(w.findAll('input[type=password]')).toHaveLength(0)
    } finally {
      w.unmount()
    }
  })
  it('does not report zero traffic if the endpoint failed', async () => {
    vi.mocked(getReport).mockRejectedValueOnce(new Error('offline'))
    const w = page()
    try {
      await flushPromises()
      expect(w.get('[role=alert]').text()).toContain('Redis')
      expect(w.find('table').exists()).toBe(false)
    } finally {
      w.unmount()
    }
  })
})
