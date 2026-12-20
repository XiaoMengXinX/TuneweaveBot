import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback, useState } from 'react'
import { Icon } from '../../components/Icon'
import { toast } from '../../components/Toast'
import { AuthBadge, CellSkeleton, Chips, Empty, ErrorState, Switch } from '../../components/ui'
import { del, get, post, type PluginInfo, type PluginUpdate, type Plugins as PluginsData, type UpdateCheck } from '../../lib/api'
import { formatBytes } from '../../lib/format'
import { useReloadMutation } from '../../lib/hooks'
import { back, push } from '../../lib/router'
import { confirmDialog, haptic, useMainButton } from '../../lib/telegram'
import { t } from '../../lib/i18n'

const usePlugins = () => useQuery({
  queryKey: ['admin', 'plugins'],
  queryFn: () => get<PluginsData>('/admin/plugins'),
  refetchInterval: 10_000,
})

const isSource = (p: PluginInfo) => p.enabled && p.capabilities.includes('provider')

// 停用或卸载音源前说明对点歌的影响。
function sourceImpact(plugin: PluginInfo, plugins: PluginInfo[]): string {
  if (!isSource(plugin)) return ''
  const next = plugins.find((p) => isSource(p) && p !== plugin)
  if (!next) return t.plugins.lastSource
  return plugin.default ? t.plugins.defaultMoves : ''
}

function usePluginToggle(plugins: PluginInfo[], onSuccess?: () => void) {
  const { mutate, isPending } = useReloadMutation({
    onSuccess,
    mutationFn: ({ name, enabled }: { name: string; enabled: boolean }) =>
      post(`/admin/plugins/${encodeURIComponent(name)}/enabled`, { enabled }),
  })
  return {
    isPending,
    async change(plugin: PluginInfo, enabled: boolean) {
      const ask = enabled
        ? t.plugins.confirmEnable(plugin.display_name)
        : t.plugins.confirmDisable(plugin.display_name) + sourceImpact(plugin, plugins)
      if (await confirmDialog(ask)) mutate({ name: plugin.name, enabled })
    },
  }
}

export function Plugins() {
  const plugins = usePlugins()
  const check = useMutation({
    mutationFn: () => post<UpdateCheck>('/admin/plugins/check'),
    onSuccess: (result) => (result.updates.length > 0 ? haptic.success() : haptic.tap()),
    onError: (error) => toast.error(error),
  })
  const apply = useReloadMutation({
    mutationFn: (names: string[]) =>
      post<{ results: PluginUpdate[]; reloading: boolean }>('/admin/plugins/update', { names }),
    onSuccess: () => check.reset(),
    shouldReload: (result) => result.reloading,
  })
  const [url, setUrl] = useState('')
  const install = useReloadMutation({
    mutationFn: (source: string) => post('/admin/plugins/install', { url: source }),
    onSuccess: () => setUrl(''),
  })

  const setDefault = useReloadMutation({
    mutationFn: (name: string) => post('/admin/plugins/default', { name }),
  })

  const toggle = usePluginToggle(plugins.data?.plugins ?? [], check.reset)
  const busy = toggle.isPending || install.isPending || apply.isPending || check.isPending || setDefault.isPending
  const updates = check.data?.updates ?? []
  const { mutate } = apply
  const onApply = useCallback(async () => {
    if (await confirmDialog(t.plugins.confirmUpdate(updates.length))) {
      mutate(updates.map((u) => u.name))
    }
  }, [mutate, updates])
  useMainButton(
    updates.length > 0 ? { text: t.plugins.updateButton(updates.length), onClick: onApply, loading: apply.isPending, disabled: busy } : null,
  )

  if (plugins.isPending) {
    return (
      <div className="page sub">
        <h1 className="large-title">{t.plugins.title}</h1>
        <CellSkeleton rows={3} />
      </div>
    )
  }
  if (plugins.isError && !plugins.data) {
    return (
      <div className="page sub">
        <ErrorState error={plugins.error} onRetry={plugins.refetch} />
      </div>
    )
  }
  const data = plugins.data
  const memory = data.plugins.reduce((total, p) => total + p.memory_bytes, 0)
  const checkable = data.plugins.some((p) => p.updatable)
  const sources = data.plugins.filter(isSource)
  const configured = data.plugins.find((p) => p.name === data.default)?.display_name ?? data.default
  const current = sources.find((p) => p.default)

  return (
    <div className="page sub">
      <h1 className="large-title">{t.plugins.title}</h1>
      <div className="stack">
        {data.rollbacks.map((rb) => (
          <div className="notice" key={rb.name}>
            <Icon name="alert" size={18} />
            <span className="selectable">
              {t.plugins.rolledBack(rb.display_name, rb.version)}
              <br />
              {rb.error}
            </span>
          </div>
        ))}
        {data.plugins.length === 0 ? (
          <Empty icon="puzzle" title={t.plugins.empty}>
            {t.plugins.emptyHint}
          </Empty>
        ) : (
          <>
            <div className="card">
              {data.plugins.map((p) => (
                <div className="cell plugin-row" key={p.name}>
                  <button className="cell-main plugin-link" onClick={() => push(`/admin/plugins/${encodeURIComponent(p.name)}`)}>
                    <span className="cell-main">
                      <span className="cell-title truncate">{p.display_name}</span>
                      <span className="cell-sub num">
                        {p.enabled ? (
                          <>
                            <span className="truncate">{p.version}</span>
                            <span>{formatBytes(p.memory_bytes)}</span>
                          </>
                        ) : t.plugins.disabled}
                      </span>
                    </span>
                    <span className="cell-side">
                      {p.default && <span className="badge accent">{t.common.default}</span>}
                      {p.auth === 'expired' && <AuthBadge auth="expired" />}
                    </span>
                    <span className="chevron">
                      <Icon name="chevron" size={18} />
                    </span>
                  </button>
                  <Switch
                    label={p.display_name}
                    checked={p.enabled}
                    disabled={busy}
                    onChange={(enabled) => toggle.change(p, enabled)}
                  />
                </div>
              ))}
            </div>
            <p className="section-note" style={{ marginTop: 0 }}>{t.plugins.totalMemory(formatBytes(memory))}</p>
          </>
        )}
      </div>

      {(current || data.default !== '') && (
        <>
          <h2 className="section-title">{t.plugins.defaultSource}</h2>
          <div className="stack">
            <Chips
              value={data.default}
              onChange={async (name) => {
                const target = sources.find((p) => p.name === name)
                const ask = target ? t.plugins.confirmDefault(target.display_name) : t.plugins.confirmDefaultAuto
                if (!busy && (await confirmDialog(ask))) setDefault.mutate(name)
              }}
              options={[{ value: '', label: t.plugins.auto }, ...sources.map((p) => ({ value: p.name, label: p.display_name }))]}
            />
            <p className="section-note" style={{ marginTop: 0 }}>
              {!current
                ? t.plugins.defaultMissing(configured)
                : data.default === ''
                  ? t.plugins.defaultAuto(current.display_name)
                  : data.default === current.name
                    ? t.plugins.defaultFixed
                    : t.plugins.defaultUnavailable(configured, current.display_name)}
            </p>
          </div>
        </>
      )}

      {data.plugins.length > 0 && (
        <>
          <h2 className="section-title">{t.plugins.updates}</h2>
          <div className="stack">
            {check.data &&
              (check.data.checked === 0 ? (
                <div className="notice">
                  <Icon name="alert" size={18} />
                  <span>{t.plugins.noneUpdatable}</span>
                </div>
              ) : updates.length === 0 && !check.data.error ? (
                <div className="notice ok">
                  <Icon name="check" size={18} />
                  <span>{t.plugins.upToDate}</span>
                </div>
              ) : null)}
            {check.data?.error && (
              <div className="notice danger">
                <Icon name="alert" size={18} />
                <span className="selectable">{t.plugins.checkError(check.data.error)}</span>
              </div>
            )}
            {updates.length > 0 && (
              <dl className="card">
                {updates.map((u) => (
                  <div className="kv" key={u.name}>
                    <dt>{u.display_name}</dt>
                    <dd className="num">
                      {u.from} → {u.to}
                    </dd>
                  </div>
                ))}
              </dl>
            )}
            {apply.data && (
              <dl className="card">
                {apply.data.results.map((r) => (
                  <div className="kv" key={r.name}>
                    <dt>{r.display_name}</dt>
                    <dd className="num" style={r.error ? { color: 'var(--danger-text)' } : undefined}>
                      {r.error ?? t.plugins.updatedTo(r.to)}
                    </dd>
                  </div>
                ))}
              </dl>
            )}
            <button className="btn" disabled={!checkable || busy} onClick={() => check.mutate()}>
              {check.isPending ? <span className="spinner" /> : <Icon name="refresh" size={18} />}
              {t.plugins.check}
            </button>
            <p className="section-note" style={{ marginTop: 0 }}>
              {checkable
                ? t.plugins.checkNote
                : t.plugins.noUpdateUrl}
            </p>
          </div>
        </>
      )}

      <h2 className="section-title">{t.plugins.install}</h2>
      <div className="stack">
        <input
          className="text-input mono"
          inputMode="url"
          placeholder={t.plugins.installPlaceholder}
          autoComplete="off"
          autoCapitalize="off"
          spellCheck={false}
          value={url}
          disabled={install.isPending}
          onChange={(e) => setUrl(e.target.value)}
        />
        <button
          className="btn"
          disabled={!url.trim() || busy}
          onClick={async () => {
            if (await confirmDialog(t.plugins.confirmInstall)) install.mutate(url.trim())
          }}
        >
          {install.isPending && <span className="spinner" />}
          {t.plugins.installButton}
        </button>
        <p className="section-note" style={{ marginTop: 0 }}>
          {t.plugins.installNote}
        </p>
      </div>
    </div>
  )
}

export function PluginDetail({ name }: { name: string }) {
  const plugins = usePlugins()
  const p = plugins.data?.plugins.find((x) => x.name === name)
  const path = `/admin/plugins/${encodeURIComponent(name)}`
  const manifest = useQuery({
    queryKey: ['admin', 'plugins', name, 'manifest'],
    queryFn: () => get<{ manifest: unknown }>(`${path}/manifest`),
    enabled: p?.enabled === true,
  })
  const toggle = usePluginToggle(plugins.data?.plugins ?? [])
  const uninstall = useReloadMutation({
    mutationFn: () => del(path),
    onSuccess: () => back(),
  })
  const client = useQueryClient()
  const auth = useMutation({
    mutationFn: ({ key, enabled }: { key: 'auth_check' | 'auth_notify'; enabled: boolean }) =>
      post(`${path}/auth`, { key, enabled }),
    onSuccess: () => client.invalidateQueries({ queryKey: ['admin'] }),
    onError: (error) => toast.error(error),
  })
  const busy = toggle.isPending || uninstall.isPending || auth.isPending
  if (plugins.isError && !plugins.data) {
    return <div className="page sub"><ErrorState error={plugins.error} onRetry={plugins.refetch} /></div>
  }

  return (
    <div className="page sub">
      <h1 className="large-title truncate">{p?.display_name ?? name}</h1>
      <div className="stack">
        {p && (
          <div className="card">
            <div className="cell">
              <span className="cell-main cell-title">{t.plugins.enabled}</span>
              <Switch
                label={t.plugins.enabled}
                checked={p.enabled}
                disabled={busy}
                onChange={(enabled) => toggle.change(p, enabled)}
              />
            </div>
          </div>
        )}
        {p?.enabled && p.auth !== 'none' && (
          <div className="card">
            {([
              ['auth_check', t.plugins.authCheck, t.plugins.checkHint],
              ['auth_notify', t.plugins.authNotify, t.plugins.notifyHint],
            ] as const).map(([key, label, hint]) => (
              <div key={key} className="cell">
                <div className="cell-main">
                  <div className="cell-title">{label}</div>
                  <div className="cell-sub">{hint}</div>
                </div>
                <Switch
                  label={label}
                  checked={auth.isPending && auth.variables.key === key ? auth.variables.enabled : p[key]}
                  disabled={busy}
                  onChange={(enabled) => auth.mutate({ key, enabled })}
                />
              </div>
            ))}
          </div>
        )}
        {p && !p.enabled && (
          <dl className="card">
            <div className="kv">
              <dt>{t.plugins.file}</dt>
              <dd className="mono selectable">{p.path}</dd>
            </div>
          </dl>
        )}
        {p?.enabled && (
          <dl className="card">
            <div className="kv">
              <dt>{t.plugins.name}</dt>
              <dd className="mono selectable">{p.name}</dd>
            </div>
            {p.auth !== 'none' && (
              <div className="kv">
                <dt>{t.hub.login}</dt>
                <dd><AuthBadge auth={p.auth} /></dd>
              </div>
            )}
            <div className="kv">
              <dt>{t.plugins.version}</dt>
              <dd className="num selectable">{p.version}</dd>
            </div>
            {p.build && (
              <div className="kv">
                <dt>{t.plugins.build}</dt>
                <dd className="num selectable">{p.build}</dd>
              </div>
            )}
            <div className="kv">
              <dt>{t.plugins.capabilities}</dt>
              <dd>{t.common.list(p.capabilities) || t.plugins.none}</dd>
            </div>
            <div className="kv">
              <dt>{t.plugins.instances}</dt>
              <dd className="num">{p.instances}</dd>
            </div>
            <div className="kv">
              <dt>{t.plugins.memory}</dt>
              <dd className="num">{formatBytes(p.memory_bytes)}</dd>
            </div>
            <div className="kv">
              <dt>{t.plugins.autoUpdate}</dt>
              <dd>{p.updatable ? t.plugins.supported : t.plugins.noUpdateDeclared}</dd>
            </div>
            <div className="kv">
              <dt>{t.plugins.file}</dt>
              <dd className="mono selectable">{p.path}</dd>
            </div>
          </dl>
        )}
      </div>
      {p?.enabled && (
        <>
          <h2 className="section-title">Manifest</h2>
          {manifest.isPending ? (
            <CellSkeleton rows={4} side={false} />
          ) : manifest.isError ? (
            <ErrorState error={manifest.error} onRetry={manifest.refetch} />
          ) : (
            <div className="card">
              <pre className="code-block">{JSON.stringify(manifest.data.manifest, null, 2)}</pre>
            </div>
          )}
        </>
      )}
      {p && (
        <button
          className="btn danger"
          style={{ marginTop: 24 }}
          disabled={busy}
          onClick={async () => {
            const ask = t.plugins.confirmUninstall(p.display_name) + sourceImpact(p, plugins.data?.plugins ?? [])
            if (await confirmDialog(ask)) uninstall.mutate()
          }}
        >
          {uninstall.isPending ? <span className="spinner" /> : <Icon name="trash" size={18} />}
          {t.plugins.uninstall}
        </button>
      )}
    </div>
  )
}
