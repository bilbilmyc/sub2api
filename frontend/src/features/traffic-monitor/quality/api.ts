import { apiClient } from '@/api/client'

export type Mode = 'screen' | 'full' | 'extend'
const perAccount = { screen: 6, full: 18, extend: 12 }
export const calls = (mode: Mode, paired: boolean) => perAccount[mode] * (paired ? 2 : 1)
export const families = ['evidence', 'capacity', 'cache', 'queue', 'ledger', 'context'] as const
export interface Summary {
  id: string
  version: string
  model: string
  effort: string
  single?: boolean
  accounts: number[]
  proxies: number[]
  started: number
  updated: number
  status: string
  total: number
  done: number
  paired: number
  valid: number
  correct: number[]
  formats: number[]
  only: number[]
  clean: number
  behind: number
  gap: number
  review: boolean
}
export interface Attempt {
  account: number
  proxy: number
  grade: string
  status: string
  answer?: string
  model: string
  effort: string
  first_ms: number
  elapsed_ms: number
  reasoning: number
  input: number
  output: number
  cached: number
}
export interface Pair {
  family: string
  variant: number
  sides: (Attempt | null)[]
}
export interface Snapshot {
  model: string
  effort: string
  version: string
  active: string
  history: Summary[]
  selected: { assessment?: TrendPoint | null; summary: Summary; pairs: Pair[] | null } | null
}
export interface Question {
  prompt: string
  reference: string
}
export interface Launch {
  mode: Mode
  candidate: number
  control?: number
  prior: string
  confirm_calls: number
}
const base = '/admin/traffic-monitor/quality'
export const readQuality = async (id: string) =>
  (await apiClient.get<Snapshot>(base, { params: { id } })).data
export const startQuality = async (input: Launch) => (await apiClient.post<Summary>(base, input)).data
export const stopQuality = async (id: string) => apiClient.post(base + '/' + id + '/cancel')
export const readQuestion = async (id: string, index: number) =>
  (await apiClient.get<Question>(base + '/' + id + '/questions/' + index)).data
export function median(results: Attempt[], field: 'first_ms' | 'reasoning') {
  const xs = results
    .map((x) => x[field])
    .filter((x) => (field === 'first_ms' ? x > 0 : x >= 0))
    .sort((a, b) => a - b)
  if (!xs.length) return null
  return (xs[Math.floor((xs.length - 1) / 2)] + xs[Math.floor(xs.length / 2)]) / 2
}

export type TrendMode = 'screen' | 'full'
export type TrendState = 'building' | 'low' | 'partial' | 'steady' | 'retest' | 'repeat'
export interface TrendPoint {
  id: string
  account: number
  proxy: number
  at: number
  correct: number
  peer: number
  peer_correct: number
  peer_valid: number
  first_ms?: number
  slowest_ms?: number
  slowest_task?: string
  timeout_task?: string
  missing: number
  format: number
  timeouts: number
  mistakes: Record<string, number>
  eligible: boolean
  count: number
  baseline: number | null
  since?: number
  state: TrendState
}
export interface Trends {
  accounts: Record<number, TrendPoint[]>
  questions: number
  model: string
  effort: string
  version: string
}

export const readTrends = async (mode: TrendMode) =>
  (await apiClient.get<Trends>(base + '/trends', { params: { mode } })).data
