<script lang="ts">
  import { onMount } from 'svelte'
  import { SettingsService } from '../bindings/github.com/dhcgn/picture-frame-control'
  import { app, checkUpdate, installUpdate, listenSync, hostOf, loadAccounts, loadFrames, probeAll } from './lib/state.svelte'
  import { lang, t } from './lib/i18n.svelte'
  import Frames from './views/Frames.svelte'
  import FrameDetail from './views/FrameDetail.svelte'
  import Assignment from './views/Assignment.svelte'
  import Sync from './views/Sync.svelte'
  import Settings from './views/Settings.svelte'

  type View = 'frames' | 'detail' | 'assignment' | 'sync' | 'settings'
  let view = $state<View>('frames')
  let current = $state('')

  onMount(async () => {
    SettingsService.Get().then((s) => (lang.current = s.language as 'de' | 'en'))
    listenSync()
    checkUpdate()
    loadAccounts()
    await loadFrames()
    probeAll()
  })

  function go(v: View) {
    if (app.dirty && view === 'assignment' && v !== 'assignment') {
      if (!confirm(t('Die Zuordnung hat ungespeicherte Änderungen. Verwerfen?', 'The assignment has unsaved changes. Discard them?'))) return
      app.dirty = false
    }
    view = v
  }

  function open(id: string) {
    current = id
    go('detail')
  }

  const immichLine = $derived.by(() => {
    const all = app.accounts ?? []
    const ok = all.filter((a) => a.state === 'ok').length
    const title = all.map((a) => `${a.name}: ${a.error || hostOf(a)}`).join('\n')
    const sub = all.length === 1 ? hostOf(all[0]) : ''
    if (!app.accounts || all.some((a) => !a.state)) return { dot: 'busy', text: 'Immich…', sub, title }
    if (!all.length) return { dot: '', text: t('Immich nicht verbunden', 'Immich not connected'), sub, title }
    if (all.length === 1) {
      const [a] = all
      if (a.state === 'ok') return { dot: 'local', text: `Immich ${a.version}`, sub, title }
      return { dot: 'error', text: a.state === 'offline' ? t('Immich nicht erreichbar', 'Immich unreachable') : t('Immich-Fehler', 'Immich error'), sub, title }
    }
    return ok === all.length
      ? { dot: 'local', text: 'Immich', sub: t(`${ok} Konten verbunden`, `${ok} accounts connected`), title }
      : { dot: 'error', text: 'Immich', sub: t(`${ok} von ${all.length} Konten verbunden`, `${ok} of ${all.length} accounts connected`), title }
  })
</script>

<div class="shell">
  <nav class="side" aria-label={t('Hauptnavigation', 'Main navigation')}>
    <div class="brand">Picture-Frame-Control<small>Immich → Frameo{#if app.update} · {app.update.current}{/if}</small></div>
    <button class="nav" aria-current={view === 'frames' || view === 'detail' ? 'page' : undefined} onclick={() => go('frames')}>
      Frames <span class="count">{app.frames.length}</span>
    </button>
    <button class="nav" aria-current={view === 'assignment' ? 'page' : undefined} onclick={() => go('assignment')}>{t('Zuordnung', 'Assignment')}</button>
    <button class="nav" aria-current={view === 'sync' ? 'page' : undefined} onclick={() => go('sync')}>
      Sync {#if app.sync.running}<span class="count"><span class="dot busy"></span>{t('läuft', 'running')}</span>{/if}
    </button>
    <button class="nav" aria-current={view === 'settings' ? 'page' : undefined} onclick={() => go('settings')}>{t('Einstellungen', 'Settings')}</button>
    {#if app.update?.available}
      <button class="update" onclick={installUpdate} title={t('Lädt die neue Version, prüft sie und startet neu', 'Downloads the new version, verifies it and restarts')}>
        {t('Update auf', 'Update to')} {app.update.latest}
      </button>
    {/if}
    <button class="foot" onclick={() => go('settings')} title={immichLine.title}>
      <span class="dot {immichLine.dot}"></span><b>{immichLine.text}</b>
      {#if immichLine.sub}<br /><span class="host">{immichLine.sub}</span>{/if}
    </button>
  </nav>

  <main>
    {#if view === 'frames'}
      <Frames onopen={open} />
    {:else if view === 'detail'}
      {#key current}
        <FrameDetail id={current} onback={() => go('frames')} onassign={() => go('assignment')} />
      {/key}
    {:else if view === 'assignment'}
      <Assignment onsettings={() => go('settings')} onframes={() => go('frames')} />
    {:else if view === 'sync'}
      <Sync onassign={() => go('assignment')} onsettings={() => go('settings')} />
    {:else}
      <Settings />
    {/if}
  </main>
</div>

{#if app.notice}
  <div class="notice {app.notice.kind}" role={app.notice.kind === 'error' ? 'alert' : 'status'}>
    <span>{app.notice.text}</span>
    <button aria-label={t('Hinweis schließen', 'Close notice')} onclick={() => (app.notice = null)}>×</button>
  </div>
{/if}

<style>
  .shell { display: grid; grid-template-columns: 228px 1fr; min-height: 100vh; }
  .side {
    background: var(--side); color: var(--side-ink); padding: 22px 14px;
    display: flex; flex-direction: column; gap: 4px; position: sticky; top: 0; height: 100vh;
    box-shadow: inset -6px 0 10px -6px rgb(0 0 0 / .6);
  }
  .brand { font-family: var(--display); font-size: 21px; line-height: 1.1; padding: 0 10px 22px; }
  .brand small { display: block; font: 12px var(--mono); color: var(--side-ink-2); margin-top: 6px; }
  .nav { all: unset; cursor: pointer; display: flex; align-items: center; gap: 10px; padding: 9px 10px; border-radius: 6px; color: var(--side-ink-2); }
  .nav:hover:not(:disabled) { color: var(--side-ink); background: rgb(255 255 255 / .05); }
  .nav:focus-visible, .foot:focus-visible { outline: 2px solid var(--brass); }
  .nav[aria-current='page'] { color: var(--side-ink); background: rgb(255 255 255 / .08); box-shadow: inset 3px 0 0 var(--brass); }
  .nav:disabled { cursor: default; opacity: .5; }
  .count { margin-left: auto; font: 12px var(--mono); color: var(--side-ink-2); }
  .update { all: unset; cursor: pointer; margin-top: auto; margin-bottom: 10px; padding: 9px 10px; border-radius: 6px; background: var(--brass); color: var(--brass-ink); font-weight: 700; font-size: 14px; }
  .update:focus-visible { outline: 2px solid var(--side-ink); }
  .update + .foot { margin-top: 0; }
  .foot { all: unset; cursor: pointer; margin-top: auto; font-size: 13px; color: var(--side-ink-2); padding: 12px 10px 0; border-top: 1px solid rgb(255 255 255 / .1); }
  .foot b { color: var(--side-ink); font-weight: 400; }
  .foot .host { font: 12px var(--mono); word-break: break-all; }
  .foot :global(.dot.error) { background: var(--del); }
  main { padding: 30px 40px 80px; min-width: 0; }

  .notice {
    position: fixed; left: 50%; bottom: 20px; transform: translateX(-50%); z-index: 10;
    display: flex; gap: 14px; align-items: center; max-width: min(640px, 90vw);
    padding: 12px 14px 12px 18px; border-radius: 8px; background: var(--ink); color: var(--mat);
    box-shadow: 0 14px 30px -12px rgb(0 0 0 / .5);
  }
  .notice.error { background: var(--del); color: #fff; }
  .notice button { all: unset; cursor: pointer; font-size: 20px; line-height: 1; padding: 0 4px; }
</style>
