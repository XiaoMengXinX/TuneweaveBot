import { useMutation } from '@tanstack/react-query'
import { Icon } from '../../components/Icon'
import { toast } from '../../components/Toast'
import { CellSkeleton, ErrorState } from '../../components/ui'
import { post, type Me, type PluginUpdate, type UpdateCheck } from '../../lib/api'
import { usePlugins, useReloadMutation } from '../../lib/hooks'
import { t } from '../../lib/i18n'
import { confirmDialog, haptic } from '../../lib/telegram'

export function Updates({ me }: { me: Me }) {
  const plugins = usePlugins()
  const check = useMutation({
    mutationFn: () => post<UpdateCheck>('/admin/plugins/check'),
    onSuccess: (result) => {
      if (result.checked === 0) void plugins.refetch()
      if (result.bot || result.updates.length > 0) haptic.success()
      else haptic.tap()
    },
    onError: (error) => toast.error(error),
  })
  const apply = useReloadMutation({
    mutationFn: (names: string[]) =>
      post<{ results: PluginUpdate[]; reloading: boolean }>('/admin/plugins/update', { names }),
    onSuccess: (result) => {
      if (result.reloading) check.reset()
    },
    shouldReload: (result) => result.reloading,
  })
  const updateBot = useReloadMutation({
    mutationFn: (token: string) => post<{ version: string }>('/admin/bot/update', { token }),
    onReload: (result, current) => {
      if (current.version === result.version) toast.ok(t.updates.updatedTo(current.version))
      else toast.error(t.updates.botFailed(current.version))
    },
  })

  const title = <h1 className="large-title">{t.updates.title}</h1>
  if (plugins.isPending) return <div className="page sub">{title}<CellSkeleton rows={3} /></div>
  if (plugins.isError && !plugins.data) {
    return <div className="page sub">{title}<ErrorState error={plugins.error} onRetry={plugins.refetch} /></div>
  }

  const data = plugins.data
  const eligible = data.plugins.filter((p) => p.enabled && p.updatable)
  const bot = check.data?.bot
  const updates = check.data?.updates ?? []
  const busy = check.isPending || apply.isPending || updateBot.isPending
  const upToDate = check.data && check.data.checked > 0 && !check.data.error && !bot && updates.length === 0

  return (
    <div className="page sub">
      {title}
      <div className="stack">
        {(data.bot_version || eligible.length > 0) && (
          <button className="btn" disabled={busy} onClick={() => {
            apply.reset()
            check.mutate()
          }}>
            {check.isPending ? <span className="spinner" /> : <Icon name="refresh" size={18} />}
            {t.updates.check}
          </button>
        )}
        {upToDate && (
          <div className="notice ok">
            <Icon name="check" size={18} />
            <span>{t.updates.upToDate}</span>
          </div>
        )}
        {check.data?.error && (
          <div className="notice danger">
            <Icon name="alert" size={18} />
            <span className="selectable">{t.updates.checkError(check.data.error)}</span>
          </div>
        )}
      </div>

      <h2 className="section-title">{t.updates.bot}</h2>
      <div className="stack">
        <dl className="card">
          <div className="kv">
            <dt>TuneweaveBot</dt>
            <dd className="num">{bot ? `${bot.from} → ${bot.to}` : data.bot_version ?? me.version}</dd>
          </div>
        </dl>
        {!data.bot_version && <p className="section-note">{t.updates.manual}</p>}
        {bot && (
          <button className="btn primary" disabled={busy} onClick={async () => {
            if (await confirmDialog(t.updates.confirmBot(bot.to))) {
              updateBot.mutate(bot.token, { onSettled: () => check.reset() })
            }
          }}>
            {updateBot.isPending && <span className="spinner" />}
            {t.updates.botButton}
          </button>
        )}
      </div>

      <h2 className="section-title">{t.updates.plugins}</h2>
      <div className="stack">
        {data.rollbacks.map((rb) => (
          <div className="notice" key={rb.name}>
            <Icon name="alert" size={18} />
            <span className="selectable">{t.updates.rolledBack(rb.display_name, rb.version)}<br />{rb.error}</span>
          </div>
        ))}
        {eligible.length === 0 ? (
          <p className="section-note">{t.updates.noneUpdatable}</p>
        ) : (
          <dl className="card">
            {eligible.map((p) => {
              const update = updates.find((u) => u.name === p.name)
              const result = apply.data?.results.find((r) => r.name === p.name)
              return (
                <div className="kv" key={p.name}>
                  <dt className="truncate" style={{ maxWidth: '45%' }}>{p.display_name}</dt>
                  {result?.error ? (
                    <dd className="selectable" style={{ color: 'var(--danger-text)' }}>{result.error}</dd>
                  ) : (
                    <dd className="num">{update ? `${update.from} → ${update.to}` : p.version}</dd>
                  )}
                </div>
              )
            })}
          </dl>
        )}
        {updates.length > 0 && (
          <>
            <button className="btn primary" disabled={busy} onClick={async () => {
              if (await confirmDialog(t.updates.confirmUpdate(updates.length))) {
                apply.mutate(updates.map((u) => u.name))
              }
            }}>
              {apply.isPending && <span className="spinner" />}
              {t.updates.updateButton(updates.length)}
            </button>
            <p className="section-note">{t.updates.checkNote}</p>
          </>
        )}
      </div>
    </div>
  )
}
