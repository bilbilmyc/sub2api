import { apiClient } from '../client'

export type Scope = 'global' | 'group' | 'key' | 'groups' | 'keys'
export type State = 'queued' | 'processing' | 'completed' | 'failed'
export interface VideoTask {
  task_id: string
  group_id: number
  key_id: number
  model: string
  source: 'public' | 'signed' | 'private' | 'file'
  mode: 'sync' | 'async'
  status: State
  stage: string
  sampling?: {
    start_seconds: number
    end_seconds: number
    requested_fps: number
    fps: number
    planned: number
    count: number
    total: number
    batch: number
  }
  started_ms: number
  running_ms?: number
  finished_ms?: number
  tokens: number
  cost: number | null
  bytes: number
  http_status?: number
  error?: string
  error_detail?: {
    reason?: string
    request_id?: string
    account_id?: number
    upstream_http?: number
    source?: 'upstream' | 'tool' | 'gateway'
    raw?: string
  }
}
export interface VideoReport {
  now_ms: number
  limits: {
    global: number
    group: number
    key: number
    groups: Record<number, number>
    keys: Record<number, number>
  }
  tasks: VideoTask[]
}

export async function report(): Promise<VideoReport> {
  return (await apiClient.get<VideoReport>('/admin/video-tasks')).data
}

export async function setLimit(scope: Scope, id: number, limit: number) {
  await apiClient.put('/admin/video-tasks/limits', { scope, id, limit })
}
