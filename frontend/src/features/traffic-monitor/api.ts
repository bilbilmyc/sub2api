import { apiClient } from '@/api/client'

export interface Stats {
  rejected: number
  total: number
  ok: number
  first: number
  first_ok: number
  switched: number
  limited: number
  auth: number
  server: number
  streak: number
  live: number
  queued: number
  ttft_p95: number
  ttft_mean: number
}
export interface Row {
  id: string
  request?: string
  task?: string
  user: number
  key: number
  group: number
  model: string
  stream: boolean
  start: number
  end?: number
  account: number
  status?: number
  stage?: string
  ttft?: number
  switches: number
  attempts?: { account: number; status?: number }[]
  truncated?: boolean
}
export interface Report {
  now: number
  limited: boolean
  dropped: number
  summary: Stats
  groups: Record<number, Stats>
  accounts: Record<number, Stats>
  live: Row[]
  recent: Row[]
}
export interface Rules {
  full: boolean
  notify: boolean
  minimum: number
  success: number
  switch: number
  limit: number
  streak: number
  queue: number
  offline: boolean
  mute_until: number
}
export interface Alert {
  kind: string
  group?: number
  account?: number
  value: number
  total: number
  at: number
  recovered: boolean
  delivery: string
}
export interface Alerts {
  now: number
  configured: boolean
  editable: boolean
  binding_error: boolean
  rules: Rules
  state: { active: Record<string, Alert>; checked: number; history: Alert[] }
}

const base = '/admin/traffic-monitor'
export async function getReport(minutes: number, group: number) {
  return (await apiClient.get<Report>(base, { params: { minutes, group } })).data
}
export async function getAlerts() {
  return (await apiClient.get<Alerts>(base + '/alerts')).data
}
export async function saveRules(r: Rules) {
  return (await apiClient.put<Rules>(base + '/rules', r)).data
}
export const rate = (n: number, d: number) => (d ? ((100 * n) / d).toFixed(1) + '%' : '—')
export const duration = (ms?: number) => (!ms ? '—' : ms < 1000 ? ms + ' ms' : (ms / 1000).toFixed(1) + ' s')
export const clock = (ms: number) => new Date(ms).toLocaleTimeString([], { hour12: false })

export async function saveBot(webhook: string, secret: string) {
  await apiClient.put(base + '/feishu', { webhook, secret })
}
export async function deleteBot() {
  await apiClient.delete(base + '/feishu')
}
export async function testBot() {
  await apiClient.post(base + '/feishu/test')
}
