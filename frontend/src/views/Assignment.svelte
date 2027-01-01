<script lang="ts">
  import { untrack } from 'svelte'
  import { SvelteSet } from 'svelte/reactivity'
  import { ImmichService } from '../../bindings/github.com/dhcgn/picture-frame-control'
  import type { Selection } from '../../bindings/github.com/dhcgn/picture-frame-control/models'
  import FrameArt from '../lib/FrameArt.svelte'
  import { accountName, accountOf, app, errText, forgetPlans, hostOf, isPortrait, loadFrames, loadSources, nameOf, notify, reachable, sourceIds, type Account, type Frame, type Source } from '../lib/state.svelte'
  import { num, t, videos } from '../lib/i18n.svelte'

  let { onsettings, onframes }: { onsettings: () => void; onframes: () => void } = $props()

  // Working copy: per frame, the ids of the albums and tags ticked for it.
  let picks = $state<Record<string, SvelteSet<string>>>({})
  function reset() {
    picks = Object.fromEntries(app.frames.map((f) => [f.id, new SvelteSet(sourceIds(f))]))
  }
  reset()

  let query = $state('')
  let onlyAssigned = $state(false)
  let onlyAccount = $state('all')
  const folded = new SvelteSet<string>()
  let saving = $state(false)

  const accounts = $derived(app.accounts ?? [])
  const several = $derived(accounts.length > 1)
  const loading = $derived(accounts.some((a) => app.sourcesLoading[a.id]))
  $effect(() => {
    if (accounts.length) untrack(() => loadSources())
  })

  const known = $derived(accounts.flatMap((a) => app.sources[a.id]?.sources ?? []))
  const kindOf = $derived(new Map([
    // What Immich cannot be asked about, or no longer has, stays what it was.
    ...app.frames.flatMap((f) => (f.sources.tags ?? []).map((id) => [id, 'tag'] as const)),
    ...known.map((s) => [s.id, s.kind] as const),
  ]))
  const keyOf = (ids: Iterable<string>) => [...ids].sort().join(',')
  const changed = (f: Frame) => keyOf(picks[f.id] ?? []) !== keyOf(sourceIds(f))
  const dirty = $derived(app.frames.some(changed))
  $effect(() => {
    app.dirty = dirty
  })

  const groups = $derived(
    accounts
      .filter((a) => !several || onlyAccount === 'all' || a.id === onlyAccount)
      .map((account) => {
        const got = app.sources[account.id]
        const all = got?.sources ?? []
        const shown = all.filter((s) => {
          if (!s.name) return false // assigned, but Immich never said what it is called
          if (query && !s.path.toLowerCase().includes(query.toLowerCase())) return false
          return !onlyAssigned || app.frames.some((f) => picks[f.id]?.has(s.id))
        })
        return {
          account, got, shown,
          away: !!got && got.state !== 'ok',
          nameless: all.some((s) => !s.name),
          albums: all.filter((s) => s.kind === 'album').length,
          tags: all.filter((s) => s.kind === 'tag').length,
          open: !folded.has(account.id) || !!query || !several,
        }
      })
      .filter((g) => !query || !g.got || g.shown.length),
  )

  /** The other accounts that see the same shared album: Immich gives it one id per server. */
  const alsoIn = (s: Source) =>
    known.filter((x) => x.kind === 'album' && x.id !== s.id && x.id.split('@')[0] === s.id.split('@')[0]).map((x) => accountName(accountOf(x.id)))

  /** Whose photos a frame gets: from accounts that answered, and from those that did not. */
  function suppliers(f: Frame) {
    const used = accounts.filter((a) => [...(picks[f.id] ?? [])].some((r) => accountOf(r) === a.id))
    return {
      ok: used.filter((a) => app.sources[a.id]?.state === 'ok').length,
      away: used.filter((a) => app.sources[a.id] && app.sources[a.id]?.state !== 'ok'),
    }
  }

  function assignedText(f: Frame) {
    const { albums, tags } = split(picks[f.id] ?? [])
    return [
      albums.length && (albums.length === 1 ? t('1 Album', '1 album') : t(`${albums.length} Alben`, `${albums.length} albums`)),
      tags.length && (tags.length === 1 ? t('1 Tag', '1 tag') : t(`${tags.length} Tags`, `${tags.length} tags`)),
    ].filter(Boolean).join(' + ')
  }

  const why = (a: Account) => (app.sources[a.id]?.error ?? '').replace(/\.$/, '')

  // What each frame's selection adds up to, recounted shortly after a change.
  let results = $state<Record<string, Selection | null | string>>({}) // null while counting, string on error
  const counted: Record<string, string> = {}
  $effect(() => {
    const keys = Object.fromEntries(app.frames.map((f) => [f.id, keyOf(reachable([...(picks[f.id] ?? [])]))]))
    const timer = setTimeout(() => {
      for (const [id, key] of Object.entries(keys)) {
        if (counted[id] === key) continue
        counted[id] = key
        count(id, key)
      }
    }, 350)
    return () => clearTimeout(timer)
  })

  function split(ids: Iterable<string>) {
    const albums: string[] = []
    const tags: string[] = []
    for (const id of ids) (kindOf.get(id) === 'tag' ? tags : albums).push(id)
    return { albums, tags }
  }

  async function count(id: string, key: string) {
    results[id] = null
    const { albums, tags } = split(key ? key.split(',') : [])
    try {
      const r = await ImmichService.Preview(albums, tags)
      if (counted[id] === key) results[id] = r
    } catch (e) {
      if (counted[id] === key) results[id] = errText(e)
    }
  }

  function toggle(frameID: string, sourceID: string) {
    const set = picks[frameID]
    if (set.has(sourceID)) set.delete(sourceID)
    else set.add(sourceID)
  }

  async function save() {
    saving = true
    try {
      for (const f of app.frames.filter(changed)) {
        const { albums, tags } = split(picks[f.id])
        await ImmichService.SetSources(f.id, albums, tags)
      }
      await loadFrames()
      reset()
      forgetPlans()
      notify(t('Zuordnung gespeichert. Auf die Frames kommt sie mit dem nächsten Sync.', 'Assignment saved. The next sync brings it to the frames.'))
    } catch (e) {
      notify(errText(e), 'error')
    } finally {
      saving = false
    }
  }

  const n = num
</script>

<div class="head">
  <div>
    <h1>{t('Zuordnung', 'Assignment')}</h1>
    <p>{t('Welche Alben und Tags auf welchen Frame kommen.', 'Which albums and tags go onto which frame.')}</p>
  </div>
  {#if accounts.length && app.frames.length}
    <div class="actions">
      <button class="btn" onclick={() => loadSources(true)} disabled={loading}>{t('Aus Immich neu laden', 'Reload from Immich')}</button>
      <button class="btn" onclick={reset} disabled={!dirty || saving}>{t('Verwerfen', 'Discard')}</button>
      <button class="btn primary" onclick={save} disabled={!dirty || saving}>{saving ? t('Speichere…', 'Saving…') : t('Speichern', 'Save')}</button>
    </div>
  {/if}
</div>

{#if app.accounts?.length === 0}
  <div class="panel empty">
    <p><strong>{t('Immich ist noch nicht verbunden.', 'Immich is not connected yet.')}</strong></p>
    <p class="muted">{t('Server-Adresse und API-Key trägst du in den Einstellungen ein.', 'Enter the server address and API key in the settings.')}</p>
    <button class="btn primary" onclick={onsettings}>{t('Zu den Einstellungen', 'Go to settings')}</button>
  </div>
{:else if app.frames.length === 0}
  <div class="panel empty">
    <p><strong>{t('Noch kein Frame gekoppelt.', 'No frame paired yet.')}</strong></p>
    <p class="muted">{t('Erst wenn ein Frame gekoppelt ist, lässt sich ihm etwas zuordnen.', 'Once a frame is paired, you can assign albums and tags to it.')}</p>
    <button class="btn primary" onclick={onframes}>{t('Zu den Frames', 'Go to frames')}</button>
  </div>
{:else if !accounts.some((a) => app.sources[a.id])}
  <p class="muted">{t('Lade Alben und Tags aus Immich und zähle ihre Bilder…', 'Loading albums and tags from Immich and counting their photos…')}</p>
{:else}
  <div class="filterbar">
    <input type="search" placeholder={t('Alben und Tags durchsuchen', 'Search albums and tags')} aria-label={t('Alben und Tags durchsuchen', 'Search albums and tags')} bind:value={query} />
    {#if several}
      <select aria-label={t('Konto', 'Account')} bind:value={onlyAccount}>
        <option value="all">{t('Alle Konten', 'All accounts')}</option>
        {#each accounts as a (a.id)}<option value={a.id}>{a.name}</option>{/each}
      </select>
    {/if}
    <label><input type="checkbox" bind:checked={onlyAssigned} /> {t('Nur zugeordnete zeigen', 'Show assigned only')}</label>
    {#if !several && groups[0] && !groups[0].away}
      <span class="muted count">{@render size(groups[0])}</span>
    {/if}
  </div>

  {#snippet size(g: { albums: number; tags: number })}
    {g.albums} {g.albums === 1 ? t('Album', 'album') : t('Alben', 'albums')} · {g.tags} {g.tags === 1 ? t('Tag', 'tag') : t('Tags', 'tags')}
  {/snippet}

  <div class="wrap panel">
    <table>
      <thead>
        <tr>
          <th>{t('Quelle', 'Source')}</th>
          <th class="num">{t('Bilder und Videos', 'Photos and videos')}</th>
          {#each app.frames as f (f.id)}
            <th class="fr">
              <div class="mini" class:portrait={isPortrait(f)}><FrameArt frame={f} mini /></div>
              <span class="fname">{nameOf(f)}</span>
            </th>
          {/each}
        </tr>
      </thead>
      <tbody>
        {#snippet rows(list: Source[], title: string, away: boolean)}
          {#if list.length}
            <tr class="grp"><th colspan={2 + app.frames.length}>{title}</th></tr>
            {#each list as s (s.id)}
              <tr>
                <!-- While searching, parents may be filtered out, so show the whole path. -->
                <td style:padding-left={`${14 + (query ? 0 : s.depth * 20)}px`} title={s.path}>
                  {#if query && s.depth}<span class="muted">{s.path.slice(0, s.path.length - s.name.length)}</span>{s.name}
                  {:else}{#if s.depth}<span class="branch">└</span>{/if}{s.name}{/if}
                  {#if s.shared}<span class="muted"> · {t('geteilt', 'shared')}{#if alsoIn(s).length}{t(', auch bei ', ', also in ')}{alsoIn(s).join(', ')}{/if}</span>{/if}
                </td>
                <td class="num mono">{s.count >= 0 ? n(s.count) : '–'}</td>
                {#each app.frames as f (f.id)}
                  <td class="c">
                    <input type="checkbox" aria-label={t(`${s.name} auf ${nameOf(f)}`, `${s.name} on ${nameOf(f)}`)} checked={picks[f.id]?.has(s.id)} disabled={away} onchange={() => toggle(f.id, s.id)} />
                  </td>
                {/each}
              </tr>
            {/each}
          {/if}
        {/snippet}
        {#each groups as g (g.account.id)}
          {#if several}
            <tr class="owner"><th colspan={2 + app.frames.length}>
              <span class="side-note" class:warn={g.away}>{#if g.away}{why(g.account)}{:else if g.got}{@render size(g)}{/if}</span>
              <button class="fold" aria-expanded={g.open} onclick={() => (folded.has(g.account.id) ? folded.delete(g.account.id) : folded.add(g.account.id))}>
                <span class="tri">▸</span><span class="oname">{g.account.name}</span><span class="mono muted">{hostOf(g.account)}</span>
              </button>
            </th></tr>
          {/if}
          {#if g.open}
            {#if !g.got}
              <tr><td colspan={2 + app.frames.length} class="muted">{t('Lade Alben und Tags…', 'Loading albums and tags…')}</td></tr>
            {:else if g.away}
              <tr><td colspan={2 + app.frames.length} class="muted">
                {#if !several}<b class="warn">{why(g.account)}.</b>{/if}
                {#if g.nameless}{t('Deine Zuordnung ist erhalten. Die Namen der Alben und Tags erscheinen, sobald Immich wieder antwortet.', 'Your assignment is kept. The names of the albums and tags appear once Immich answers again.')}
                {:else if g.got.sources?.length}{t('Nur Zugeordnetes, Stand vom letzten Laden. Änderbar, sobald das Konto wieder erreichbar ist.', 'Only what is assigned, as last loaded. You can change it once the account is reachable again.')}
                {:else}{t('Nichts zugeordnet.', 'Nothing assigned.')}{/if}
              </td></tr>
            {/if}
            {@render rows(g.shown.filter((s) => s.kind === 'album'), t('Alben', 'Albums'), g.away)}
            {@render rows(g.shown.filter((s) => s.kind === 'tag'), 'Tags', g.away)}
            {#if g.got && !g.away && !g.shown.length && !query}
              <tr><td colspan={2 + app.frames.length} class="muted">{g.got.sources?.length ? t('Nichts zugeordnet.', 'Nothing assigned.') : t('Keine Alben oder Tags.', 'No albums or tags.')}</td></tr>
            {/if}
          {/if}
        {/each}
        {#if groups.length === 0}
          <tr><td colspan={2 + app.frames.length} class="muted">{t('Keine Alben oder Tags passen zur Suche.', 'No albums or tags match the search.')}</td></tr>
        {/if}
      </tbody>
      <tfoot>
        <tr>
          <td colspan="2"><b>{t('Ergebnis je Frame', 'Result per frame')}</b><br /><span class="muted">{several
            ? t('Gleiche Bilder aus mehreren Konten sind hier noch mitgezählt. Die genaue Zahl zeigt die Sync-Vorschau.', 'The same photo in several accounts is still counted here. The sync preview shows the exact number.')
            : groups[0]?.away ? '' : t('Doppelte nur einmal gezählt', 'Duplicates counted once')}</span></td>
          {#each app.frames as f (f.id)}
            {@const r = results[f.id]}
            {@const from = suppliers(f)}
            <td class="c">
              {#if !picks[f.id]?.size}
                <span class="muted">{t('Nichts zugeordnet', 'Nothing assigned')}</span>
              {:else if from.away.length && !from.ok}
                {assignedText(f)} {t('zugeordnet', 'assigned')}
              {:else if r === null || r === undefined}
                <span class="muted">{t('zähle…', 'counting…')}</span>
              {:else if typeof r === 'string'}
                <span class="warn" title={r}>{t('Fehler', 'Error')}</span>
              {:else}
                <span class="big">{#if from.ok > 1}<small>{t('bis zu', 'up to')}</small>{' '}{/if}{n(r.images)}</span>
                {#if !f.limit}{t('kein Limit', 'no limit')}{:else if from.ok > 1}{t(`Limit ${n(f.limit)}`, `limit ${n(f.limit)}`)}{:else}{t(`von ${n(f.limit)}`, `of ${n(f.limit)}`)}{/if}
                {#if f.limit && from.ok === 1 && r.images > f.limit}<br /><span class="warn">{t(`${n(r.images - f.limit)} über dem Limit`, `${n(r.images - f.limit)} over the limit`)}</span>{/if}
                {#if r.videos}<br /><span class="muted">{t(`dazu ${videos(r.videos)}, wenn ffmpeg eingerichtet ist`, `plus ${videos(r.videos)} when ffmpeg is set up`)}</span>{/if}
              {/if}
              {#if several && from.away.length}<br /><span class="warn">{t('ohne', 'without')} {from.away.map((a) => a.name).join(', ')}</span>{/if}
            </td>
          {/each}
        </tr>
      </tfoot>
    </table>
  </div>
{/if}

<style>
  .empty { padding: 22px 24px; }
  .empty p { margin: 0 0 10px; }
  .filterbar { display: flex; gap: 14px; align-items: center; margin-bottom: 14px; flex-wrap: wrap; }
  .filterbar input[type='search'] { border: 1px solid var(--rule); background: var(--mat); border-radius: 6px; padding: 8px 12px; width: 280px; }
  .filterbar select { border: 1px solid var(--rule); background: var(--mat); border-radius: 6px; padding: 8px 10px; }
  .filterbar .count { margin-left: auto; }
  .wrap { overflow: auto; max-height: calc(100vh - 230px); }
  table { border-collapse: separate; border-spacing: 0; width: 100%; }
  th, td { padding: 9px 14px; border-bottom: 1px solid var(--rule); text-align: left; background: var(--mat); }
  thead th { position: sticky; top: 0; z-index: 1; vertical-align: bottom; font-weight: 400; }
  .num { text-align: right; white-space: nowrap; color: var(--ink-2); }
  .fr { text-align: center; width: 130px; }
  .mini { width: 56px; margin: 0 auto 8px; }
  .mini.portrait { width: 34px; }
  .fname { font-family: var(--display); font-size: 16px; }
  .c { text-align: center; }
  input[type='checkbox'] { width: 18px; height: 18px; accent-color: var(--brass); cursor: pointer; }
  .filterbar input[type='checkbox'] { width: auto; height: auto; }
  tr.grp th { background: var(--wall-2); font: 12px var(--mono); text-transform: uppercase; letter-spacing: .08em; color: var(--ink-2); }
  input[type='checkbox']:disabled { cursor: not-allowed; }
  tr.owner th { border-top: 2px solid var(--ink-2); padding: 14px; font-weight: 400; }
  tbody tr.owner:first-child th { border-top: none; }
  .fold { all: unset; cursor: pointer; display: inline-flex; gap: 10px; align-items: baseline; }
  .fold:focus-visible { outline: 2px solid var(--brass); outline-offset: 3px; }
  .tri { display: inline-block; width: 10px; color: var(--ink-2); transition: transform .15s; }
  .fold[aria-expanded='true'] .tri { transform: rotate(90deg); }
  .oname { font-family: var(--display); font-size: 19px; }
  .side-note { float: right; font-size: 13px; color: var(--ink-2); padding-top: 4px; }
  .side-note.warn { color: var(--del); }
  .branch { color: var(--rule); margin-right: 6px; }
  tfoot td { position: sticky; bottom: 0; background: var(--wall-2); border-top: 2px solid var(--ink); font-size: 13px; vertical-align: top; }
  .big { font-family: var(--display); font-size: 22px; display: block; }
  .big small { font: 13px var(--ui); color: var(--ink-2); }
</style>
