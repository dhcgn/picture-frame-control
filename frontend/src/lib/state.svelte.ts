import { Events } from '@wailsio/runtime'
import { FrameService, ImmichService, SyncService, UpdateService } from '../../bindings/github.com/dhcgn/picture-frame-control'
import type {
  Account, AccountSources, FramePlan, FrameResult, FrameStatus, Source, SyncLog, SyncProgress, UpdateInfo,
} from '../../bindings/github.com/dhcgn/picture-frame-control/models'
import type { Frame } from '../../bindings/github.com/dhcgn/picture-frame-control/internal/store/models'
import { t } from './i18n.svelte'

export type { Account, Frame, FramePlan, FrameStatus, Source }

/** Shared app state. */
export const app = $state({
  frames: [] as Frame[],
  status: {} as Record<string, FrameStatus | undefined>, // undefined while connecting
  notice: null as null | { text: string; kind: 'error' | 'ok' },
  accounts: null as Account[] | null, // the Immich accounts, in the user's order; null until read
  // By account id. Each account loads on its own, once per session.
  sources: {} as Record<string, AccountSources | undefined>, // its albums and tags
  sourcesLoading: {} as Record<string, boolean>,
  dirty: false, // unsaved edits in the assignment matrix
  update: null as UpdateInfo | null,
  // Kept here, not in the view, so a running sync survives switching views.
  sync: {
    plans: null as FramePlan[] | null,
    planning: false,
    running: false,
    progress: {} as Record<string, SyncProgress>,
    log: [] as SyncLog[],
    results: null as FrameResult[] | null,
  },
})

/** Shows the running version at once, then asks GitHub for a newer one. */
export async function checkUpdate() {
  app.update ??= await UpdateService.Version()
  app.update = await UpdateService.Check()
}

/** Opens the update window; it downloads, verifies and restarts. */
export async function installUpdate() {
  try {
    await UpdateService.Install()
  } catch (e) {
    notify(errText(e), 'error')
  }
}

/** Subscribes to the sync events; call once. */
export function listenSync() {
  Events.On('sync:progress', (ev) => {
    const p = ev.data as SyncProgress
    app.sync.progress[p.frame] = p
  })
  Events.On('sync:log', (ev) => {
    app.sync.log.push(ev.data as SyncLog)
  })
}

export async function planSync() {
  app.sync.planning = true
  try {
    app.sync.plans = (await SyncService.Preview(app.frames.map((f) => f.id))) ?? []
    recheck(app.sync.plans.flatMap((p) => p.accounts ?? []))
  } catch (e) {
    notify(errText(e), 'error')
  } finally {
    app.sync.planning = false
  }
}

/** Reads the list of accounts and contacts them: all, or those given. */
export async function loadAccounts(check?: string[]) {
  const before = app.accounts ?? []
  const list = (await ImmichService.Accounts()) ?? []
  const ask = list.filter((a) => !check || check.includes(a.id))
  app.accounts = list.map((a) => (ask.includes(a) ? a : (before.find((b) => b.id === a.id) ?? a)))
  await Promise.all(
    ask.map(async ({ id }) => {
      try {
        const now = await ImmichService.Check(id)
        const i = app.accounts!.findIndex((a) => a.id === id)
        if (i >= 0) app.accounts![i] = now
      } catch {
        // removed in the meantime
      }
    }),
  )
}

/** Contacts the accounts again that just turned out to be in another state than shown. */
function recheck(seen: { account: string; state: string }[]) {
  const other = (app.accounts ?? []).filter((a) => a.state && seen.some((s) => s.account === a.id && s.state !== a.state))
  if (other.length) loadAccounts(other.map((a) => a.id))
}

/** Why an account cannot be asked, with its name unless that is the server the text names anyway. */
export function troubleOf(id: string, error: string): string {
  const name = accountName(id), text = error.replace(/\.$/, '')
  return text.startsWith(name) ? text : `${name}: ${text}`
}

/** "https://photos.example.lan" -> "photos.example.lan" */
export const hostOf = (a: Account) => a.server.replace(/^https?:\/\//, '')

/** The account an album or tag belongs to. Same mark as Go's account.Ref. */
export const accountOf = (ref: string) => ref.split('@')[1] ?? ''

export const accountName = (id: string) => app.accounts?.find((a) => a.id === id)?.name ?? ''

let round = 0 // answers from an earlier round are out of date

/** Loads what is missing, and again what could not be loaded; with force, everything. */
export async function loadSources(force = false) {
  if (force) round++
  const now = round
  await Promise.all(
    (app.accounts ?? []).map(async ({ id }) => {
      if (!force && (app.sourcesLoading[id] || app.sources[id]?.state === 'ok')) return
      app.sourcesLoading[id] = true
      let got: AccountSources
      try {
        got = await ImmichService.Sources(id)
      } catch (e) {
        got = { account: id, state: 'error', error: errText(e), sources: [] }
      }
      if (now !== round) return
      app.sources[id] = got
      app.sourcesLoading[id] = false
      recheck([got])
    }),
  )
}

/** After the accounts changed: what was loaded or planned may be wrong. */
export function forgetImmich() {
  app.sources = {}
  app.sourcesLoading = {}
  round++
  forgetPlans()
}

/** The preview no longer matches. A running sync shows its plans to the end. */
export function forgetPlans() {
  if (!app.sync.running) app.sync.plans = null
}

/** Those of the albums and tags whose account answered. */
export const reachable = (refs: string[]) => refs.filter((r) => app.sources[accountOf(r)]?.state === 'ok')

/**
 * The user's name for a frame, else the place it reports, else its own name
 * (in Frameo, the owner's), else one from its id. Same order as Go's
 * store.Frame.DisplayName.
 */
export function nameOf(f: Frame): string {
  return f.name || f.place || f.frameName || `Frame ${f.id.slice(0, 6)}`
}

/** What the frame reports about itself that the title does not already say. */
export function aboutOf(f: Frame): string {
  const title = nameOf(f)
  return [
    f.place && f.place !== title ? t(`Standort ${f.place}`, `Location ${f.place}`) : '',
    f.frameName && f.frameName !== title ? t(`Besitzer ${f.frameName}`, `Owner ${f.frameName}`) : '',
  ]
    .filter(Boolean)
    .join(' · ')
}

/** Album and tag ids assigned to a frame. */
export function sourceIds(f: Frame): string[] {
  return [...(f.sources.albums ?? []), ...(f.sources.tags ?? [])]
}

let noticeTimer: ReturnType<typeof setTimeout>
export function notify(text: string, kind: 'error' | 'ok' = 'ok') {
  app.notice = { text, kind }
  clearTimeout(noticeTimer)
  noticeTimer = setTimeout(() => (app.notice = null), kind === 'error' ? 9000 : 4000)
}

/** Message of an error thrown by a Go call. */
export function errText(e: unknown): string {
  if (e && typeof e === 'object' && 'message' in e) return String((e as Error).message)
  return String(e)
}

export async function loadFrames() {
  app.frames = (await FrameService.List()) ?? []
}

export async function probe(id: string) {
  app.status[id] = undefined
  try {
    app.status[id] = await FrameService.Probe(id)
    await loadFrames() // Probe may have learned the screen size
  } catch (e) {
    app.status[id] = { online: false, via: '', error: errText(e), canView: false, canManage: false, count: -1, recent: null }
  }
}

export function probeAll() {
  return Promise.all(app.frames.map((f) => probe(f.id)))
}

/** Screen size as the frame stands: rotated frames swap width and height. */
export function screenOf(f: Frame) {
  const { w, h } = f.screen
  return f.rotate ? { w: h, h: w } : { w, h }
}

export function isPortrait(f: Frame) {
  const s = screenOf(f)
  return s.h > s.w
}

export function statusLine(s: FrameStatus | undefined): { dot: string; text: string } {
  if (!s) return { dot: 'busy', text: t('Verbinde…', 'Connecting…') }
  if (!s.online) return { dot: '', text: t('Nicht erreichbar', 'Not reachable') }
  return s.via === 'local'
    ? { dot: 'local', text: t('Lokal verbunden', 'Connected locally') }
    : { dot: 'relay', text: t('Über Relay verbunden', 'Connected via relay') }
}
