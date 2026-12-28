import type { LogEntry } from '../../lib/api'

const severity: Record<string, number> = { PANIC: 6, FATAL: 5, ERROR: 4, WARNING: 3, INFO: 2, DEBUG: 1 }

export interface LogGroup {
  key: string
  summary: LogEntry
  entries: LogEntry[]
}

// 接口已按级别筛选并按时间倒序返回。同一请求以最严重的记录作摘要，同级取最新一条。
export function groupLogs(entries: LogEntry[]): LogGroup[] {
  const groups: LogGroup[] = []
  const requests = new Map<string, LogGroup>()
  const seen = new Map<string, number>()
  for (const entry of entries) {
    const id = entry.request_id
    if (!id) {
      // 系统和旧版日志逐条展示。重复条目从最早一条编号，轮询追加时保持展开状态。
      const key = JSON.stringify([entry.time, entry.level, entry.module, entry.message, entry.caller])
      seen.set(key, (seen.get(key) ?? 0) + 1)
      groups.push({ key, summary: entry, entries: [entry] })
      continue
    }
    const group = requests.get(id)
    if (group) {
      group.entries.push(entry)
      if ((severity[entry.level] ?? 0) > (severity[group.summary.level] ?? 0)) group.summary = entry
    } else {
      const next = { key: id, summary: entry, entries: [entry] }
      groups.push(next)
      requests.set(id, next)
    }
  }
  for (const group of groups) {
    if (!group.summary.request_id) {
      const n = seen.get(group.key)!
      seen.set(group.key, n - 1)
      group.key += n
    }
  }
  return groups
}
