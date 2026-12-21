import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useState, useSyncExternalStore } from 'react'
import { toast } from '../components/Toast'
import { get, post, type Me, type Plugins } from './api'
import { haptic } from './telegram'
import { t } from './i18n'

export function useDebounced<T>(value: T, ms = 250): T {
  const [debounced, setDebounced] = useState(value)
  useEffect(() => {
    const timer = setTimeout(() => setDebounced(value), ms)
    return () => clearTimeout(timer)
  }, [value, ms])
  return debounced
}

export const usePlugins = () => useQuery({
  queryKey: ['admin', 'plugins'],
  queryFn: () => get<Plugins>('/admin/plugins'),
  refetchInterval: 10_000,
})

export interface SongRef {
  provider: string
  id: string
  sub?: string
}

export const refKey = (ref: SongRef) => `${ref.provider}:${ref.sub ?? ''}:${ref.id}`

/** 让 bot 把歌曲发到私聊；sending 是正在提交的歌曲 key */
export function useSendSong() {
  const client = useQueryClient()
  const mutation = useMutation({
    mutationFn: (ref: SongRef) => post('/music', ref),
    onSuccess: () => {
      toast.ok(t.send.done)
      // 点歌记录稍后才写入，延迟刷新概览与列表
      setTimeout(() => {
        client.invalidateQueries({ queryKey: ['overview'] })
        client.invalidateQueries({ queryKey: ['songs'] })
      }, 4000)
    },
    onError: (error) => toast.error(error),
  })
  return {
    send(ref: SongRef) {
      if (mutation.isPending) return
      haptic.tap()
      mutation.mutate(ref)
    },
    sending: mutation.isPending && mutation.variables ? refKey(mutation.variables) : null,
  }
}

// ---- 重载等待 ----

let reloading = false
const listeners = new Set<() => void>()
const setReloading = (value: boolean) => {
  reloading = value
  listeners.forEach((fn) => fn())
}

export function useReloading(): boolean {
  return useSyncExternalStore(
    (fn) => {
      listeners.add(fn)
      return () => listeners.delete(fn)
    },
    () => reloading,
  )
}

const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms))

async function awaitReload(generation: string) {
  // 在途任务结束后才真正重载，HTTP 服务可能在两次轮询之间就已恢复。
  const deadline = Date.now() + 10 * 60 * 1000
  while (Date.now() < deadline) {
    await sleep(1200)
    const me = await get<Me>('/me').catch(() => null)
    if (me && me.generation !== generation) return me
  }
}

export function useReloadMutation<T, V = void>({ mutationFn, onSuccess, shouldReload, onReload }: {
  mutationFn: (variables: V) => Promise<T>
  onSuccess?: (data: T) => void
  shouldReload?: (data: T) => boolean
  onReload?: (data: T, me: Me) => void
}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn,
    // 面板打开期间也可能从其他入口重载，提交前读取当前代次。
    onMutate: async () => (await get<Me>('/me')).generation,
    onSuccess: async (data, _, generation) => {
      onSuccess?.(data)
      if (reloading || (shouldReload && !shouldReload(data))) return
      setReloading(true)
      const me = await awaitReload(generation)
      setReloading(false)
      if (!me) {
        toast.error(t.common.reloadTimeout)
        return
      }
      client.setQueryData(['me'], me)
      await client.invalidateQueries({ predicate: (q) => q.queryKey[0] !== 'me' })
      if (onReload) onReload(data, me)
      else toast.ok(t.common.reloadDone)
    },
    onError: (error) => toast.error(error),
  })
}
