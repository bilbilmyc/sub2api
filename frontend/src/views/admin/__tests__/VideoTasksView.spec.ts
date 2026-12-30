import { describe, expect, it, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import VideoTasksView from '../VideoTasksView.vue'
import videoTasks from '@/i18n/locales/zh/videoTasks'
import { report, setLimit } from '@/api/admin/videoTasks'

vi.mock('@/api/admin/videoTasks', () => ({ report: vi.fn(), setLimit: vi.fn() }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
vi.mock('@/components/common/Pagination.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/api/admin/groups', () => ({
  default: {},
  getAll: async () => [
    { id: 14, name: '自用' },
    { id: 2, name: '渠道' }
  ]
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() }) }))

const snapshot = {
  now_ms: 20000,
  limits: { global: 8, group: 2, key: 2, groups: { 14: 4 }, keys: { 39: 1 } },
  tasks: [
    {
      task_id: 'vt_abcd',
      group_id: 2,
      key_id: 39,
      status: 'failed',
      source: 'signed',
      stage: 'uploading',
      error: 'upstream_timeout',
      http_status: 504,
      started_ms: 10000,
      finished_ms: 11000,
      bytes: 0,
      cost: null,
      tokens: 0,
      mode: 'async',
      model: 'test'
    },
    {
      task_id: 'vt_efgh',
      group_id: 14,
      key_id: 31,
      status: 'processing',
      source: 'private',
      stage: 'analyzing',
      started_ms: 5000,
      bytes: 1048576,
      cost: null,
      tokens: 0,
      mode: 'sync',
      model: 'test'
    }
  ]
} as const

function page() {
  const i18n = createI18n({ legacy: false, locale: 'zh', messages: { zh: { videoTasks } } })
  return mount(VideoTasksView, {
    global: {
      plugins: [i18n],
      stubs: {
        AppLayout: { template: '<main><slot /></main>' },
        BaseDialog: { props: ['show'], template: '<section v-if="show"><slot /></section>' },
        Icon: true,
        Pagination: true
      }
    }
  })
}

describe('video task operations', () => {
  it('filters by numeric key and edits the corresponding override', async () => {
    vi.mocked(report).mockResolvedValue({ ...snapshot, tasks: [...snapshot.tasks] })
    const w = page()
    try {
      await flushPromises()
      expect(w.text()).toContain('1 / 8')
      expect(w.findAll('tbody tr')).toHaveLength(2)
      await w.get('input[type=search]').setValue('39')
      expect(w.findAll('tbody tr')).toHaveLength(1)
      await w.get('tbody tr td button').trigger('click')
      expect(w.text()).toContain('504 upstream_timeout')
      expect(w.text()).toContain('此任务未记录可展示的原始报错')
      expect(w.find('details').exists()).toBe(false)
      await w
        .findAll('button')
        .find((b) => b.text() === '调整此 Key 并发')!
        .trigger('click')
      expect((w.get('input[type=number]').element as HTMLInputElement).value).toBe('39')
      const count = w.get('form').findAll('select')[1]
      expect((count.element as HTMLSelectElement).value).toBe('1')
      expect(count.findAll('option')).toHaveLength(32)
      await count.setValue('2')
      await w.get('form').trigger('submit')
      await flushPromises()
      expect(setLimit).toHaveBeenCalledWith('keys', 39, 2)
      expect(w.find('form').exists()).toBe(false)
    } finally {
      w.unmount()
    }
  })
  it('keeps waiting jobs out of occupancy and completion metrics', async () => {
    vi.mocked(report).mockResolvedValue({
      ...snapshot,
      tasks: [
        ...snapshot.tasks,
        { ...snapshot.tasks[1], task_id: 'vt_wait', mode: 'async', status: 'queued', stage: 'queued' }
      ]
    })
    const w = page()
    try {
      await flushPromises()
      expect(w.text()).toContain('1 / 8')
      expect(w.text()).toContain('1.0 s')
      await w.findAll('button').find((b) => b.text() === '排队中 1')!.trigger('click')
      expect(w.findAll('tbody tr')).toHaveLength(1)
      await w.get('tbody tr td button').trigger('click')
      expect(w.text()).toContain('排队耗时')
      expect(w.text()).toContain('15.0 s')
    } finally {
      w.unmount()
    }
  })
  it('shows the last sampling window and the specific failure code', async () => {
    vi.mocked(report).mockResolvedValue({
      ...snapshot,
      tasks: [{
        ...snapshot.tasks[0], stage: 'sampling', error: 'video_frame_read_failed', http_status: 502,
        error_detail: {
          account_id: 101, upstream_http: 503, request_id: 'req-example', source: 'upstream',
          raw: 'Video decoder failed [redacted]'
        },
        sampling: {
          start_seconds: 0.4, end_seconds: 0.8, requested_fps: 60, fps: 30,
          planned: 12, count: 0, total: 12, batch: 2
        }
      }]
    })
    const w = page()
    try {
      await flushPromises()
      await w.get('tbody tr td button').trigger('click')
      expect(w.text()).toContain('抽帧工具调用失败')
      expect(w.text()).toContain('502 video_frame_read_failed')
      expect(w.text()).toContain('0.4–0.8 s')
      expect(w.text()).toContain('60 / 30 FPS')
      expect(w.text()).toContain('0 / 12')
      expect(w.text()).toContain('12 / 2')
      expect(w.text()).toContain('第 2 批抽帧失败')
      expect(w.text()).toContain('上游账号 #101')
      expect(w.text()).toContain('上游 HTTP 503')
      expect(w.get('summary').text()).toContain('原始报错（已脱敏）')
      expect(w.get('details').attributes('open')).toBeUndefined()
      expect(w.get('pre').text()).toBe('Video decoder failed [redacted]')
      const writeText = vi.fn().mockResolvedValue(undefined)
      vi.stubGlobal('navigator', { clipboard: { writeText } })
      await w.get('button[aria-label="复制 Request ID"]').trigger('click')
      expect(writeText).toHaveBeenCalledWith('req-example')
    } finally {
      vi.unstubAllGlobals()
      w.unmount()
    }
  })
  it('keeps the completed dialog free of failure diagnostics', async () => {
    vi.mocked(report).mockResolvedValue({
      ...snapshot,
      tasks: [{ ...snapshot.tasks[0], status: 'completed', error_detail: { raw: 'stale' } }]
    })
    const w = page()
    try {
      await flushPromises()
      await w.get('tbody tr td button').trigger('click')
      expect(w.text()).not.toContain('失败原因')
      expect(w.find('details').exists()).toBe(false)
    } finally {
      w.unmount()
    }
  })
  it('shows a recoverable error without inventing empty statistics', async () => {
    vi.mocked(report).mockRejectedValueOnce(new Error('offline'))
    const w = page()
    try {
      await flushPromises()
      expect(w.get('[role=alert]').text()).toContain('无法获取任务')
      expect(w.find('table').exists()).toBe(false)
    } finally {
      w.unmount()
    }
  })
})
