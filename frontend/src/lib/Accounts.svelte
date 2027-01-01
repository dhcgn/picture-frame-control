<script lang="ts">
  import { tick } from 'svelte'
  import { ImmichService, SyncService } from '../../bindings/github.com/dhcgn/picture-frame-control'
  import type { FramePhotos } from '../../bindings/github.com/dhcgn/picture-frame-control/models'
  import { app, errText, forgetImmich, forgetPlans, hostOf, loadAccounts, loadFrames, loadSources, nameOf, notify, type Account } from './state.svelte'
  import { photos, t } from './i18n.svelte'

  const list = $derived(app.accounts ?? [])
  const several = $derived(list.length > 1)

  // ---- add and edit ----
  let editor: HTMLDialogElement
  let editing = $state<Account | null>(null) // null: a new account
  let server = $state('')
  let apiKey = $state('')
  let name = $state('')
  let busy = $state(false)
  let error = $state('')
  const servers = $derived([...new Set(list.map((a) => a.server))])

  function edit(a: Account | null) {
    editing = a
    server = a?.server ?? ''
    apiKey = ''
    name = a?.custom ?? ''
    error = ''
    editor.showModal()
  }

  async function save(e: SubmitEvent) {
    e.preventDefault()
    busy = true
    error = ''
    try {
      if (editing) await ImmichService.UpdateAccount(editing.id, server, apiKey, name)
      else await ImmichService.AddAccount(server, apiKey, name)
      editor.close()
      const known = list.map((a) => a.id)
      const changed = editing ? [editing.id] : ((await ImmichService.Accounts()) ?? []).map((a) => a.id).filter((id) => !known.includes(id))
      forgetImmich()
      await loadAccounts(changed)
      loadSources()
    } catch (err) {
      error = errText(err)
    } finally {
      busy = false
      apiKey = ''
    }
  }

  async function retry(a: Account) {
    await loadAccounts([a.id])
    forgetPlans()
    loadSources()
  }

  // ---- order ----
  let order = $state<HTMLOListElement>()
  async function move(a: Account, by: number) {
    try {
      await ImmichService.MoveAccount(a.id, by)
      await loadAccounts([])
      forgetPlans()
    } catch (e) {
      notify(errText(e), 'error')
    }
    await tick() // keep the focus on the moved account, also at the end of the list
    const buttons = [...(order?.querySelectorAll<HTMLButtonElement>(`[data-id="${a.id}"] .order button`) ?? [])]
    ;(buttons.find((b) => b.dataset.by === String(by) && !b.disabled) ?? buttons.find((b) => !b.disabled))?.focus()
  }

  // ---- remove ----
  let remover: HTMLDialogElement
  let leaving = $state<Account | null>(null)
  let affected = $state<FramePhotos[]>([])

  async function askRemove(a: Account) {
    try {
      affected = (await SyncService.PhotosOf(a.id)) ?? []
      leaving = a
      remover.showModal()
    } catch (e) {
      notify(errText(e), 'error')
    }
  }

  async function remove() {
    if (!leaving) return
    try {
      await ImmichService.RemoveAccount(leaving.id)
      forgetImmich()
      await Promise.all([loadAccounts([]), loadFrames()])
      loadSources()
    } catch (e) {
      notify(errText(e), 'error')
    } finally {
      remover.close()
    }
  }

  const frameName = (id: string) => {
    const f = app.frames.find((x) => x.id === id)
    return f ? nameOf(f) : id.slice(0, 6)
  }
</script>

<h2 class="group-title">{t('Immich-Konten', 'Immich accounts')}</h2>
<div class="panel">
  {#if list.length}
    <ol class="accts" bind:this={order}>
      {#each list as a, i (a.id)}
        <li class="acct" class:single={!several} data-id={a.id}>
          {#if several}
            <div class="order">
              <button data-by="-1" disabled={i === 0} onclick={() => move(a, -1)} aria-label={t(`${a.name} nach oben`, `Move ${a.name} up`)}>▲</button>
              <button data-by="1" disabled={i === list.length - 1} onclick={() => move(a, 1)} aria-label={t(`${a.name} nach unten`, `Move ${a.name} down`)}>▼</button>
            </div>
          {/if}
          <div>
            <div class="name">{a.name}</div>
            <div class="where">
              {#if a.name === hostOf(a) && !a.user}
                {t('Der Name kommt aus Immich, sobald es antwortet.', 'The name comes from Immich once it answers.')}
              {:else}
                {#if a.user && a.user !== a.name}{t('Benutzer', 'User')} {a.user} ·{/if}
                <span class="mono">{hostOf(a)}</span>
              {/if}
            </div>
            {#if !a.state}
              <div class="state muted">{t('Prüfe…', 'Checking…')}</div>
            {:else if a.state === 'ok'}
              <div class="state ok">{t(`Verbunden mit Immich ${a.version}`, `Connected to Immich ${a.version}`)}</div>
            {:else}
              <div class="state warn">{a.error.replace(/\.$/, '')}. {t('Bilder dieses Kontos bleiben bis dahin unverändert auf den Frames.', 'Until this is fixed, photos from this account stay on the frames unchanged.')}</div>
            {/if}
          </div>
          <div class="btns">
            {#if a.state === 'offline' || a.state === 'error'}<button class="btn" onclick={() => retry(a)}>{t('Erneut versuchen', 'Try again')}</button>{/if}
            <button class="btn" class:primary={a.state === 'key'} onclick={() => edit(a)}>{a.state === 'key' ? t('Neuen Key eintragen…', 'Enter new key…') : t('Bearbeiten…', 'Edit…')}</button>
            <button class="btn danger" onclick={() => askRemove(a)} disabled={app.sync.running}>{t('Entfernen…', 'Remove…')}</button>
          </div>
        </li>
      {/each}
    </ol>
  {:else if app.accounts}
    <div class="empty">
      <p><strong>{t('Noch kein Immich-Konto.', 'No Immich account yet.')}</strong></p>
      <p class="muted">{t('Du brauchst die Server-Adresse und einen API-Key aus den Kontoeinstellungen in Immich.', 'You need the server address and an API key from the account settings in Immich.')}</p>
    </div>
  {/if}
  <div class="foot">
    <button class="btn" class:primary={app.accounts?.length === 0} onclick={() => edit(null)}>{t('Konto hinzufügen…', 'Add account…')}</button>
    {#if several}
      <p class="hint">{t('Liegt dasselbe Bild in mehreren Konten, kommt es einmal auf den Frame: mit der Bildunterschrift des Kontos, das hier weiter oben steht.',
        'If the same photo is in several accounts, it goes onto the frame once, with the caption from the account higher in this list.')}</p>
    {/if}
  </div>
</div>

<dialog bind:this={editor} aria-labelledby="acct-title">
  <form onsubmit={save}>
    <div class="in">
      <h2 id="acct-title">{editing ? t('Konto bearbeiten', 'Edit account') : t('Immich-Konto hinzufügen', 'Add Immich account')}</h2>
      <label for="acct-server">{t('Server-Adresse', 'Server address')}</label>
      <input id="acct-server" list="acct-servers" inputmode="url" placeholder="https://photos.example.lan" bind:value={server} required disabled={busy} />
      <datalist id="acct-servers">{#each servers as s (s)}<option value={s}></option>{/each}</datalist>
      <p class="hint">{t('Ohne /api am Ende. Immich 3.2 oder neuer.', 'Without /api at the end. Immich 3.2 or later.')}</p>
      <label for="acct-key">API-Key</label>
      <input id="acct-key" type="password" autocomplete="off" bind:value={apiKey} required={!editing || editing.state === 'key'} disabled={busy}
        placeholder={!editing ? '' : editing.state === 'key' ? t('Abgelehnt. Neuen Key eintragen', 'Rejected. Enter a new key') : t('Gespeichert. Leer lassen, um ihn zu behalten', 'Saved. Leave empty to keep it')} />
      <p class="hint">{t('Die Person, der das Konto gehört, erstellt ihn in Immich unter Kontoeinstellungen → API-Schlüssel. Er braucht Lesezugriff auf Alben, Tags und Assets sowie Ansehen und Herunterladen von Assets. Die App speichert ihn verschlüsselt.',
        'The person who owns the account creates it in Immich under account settings → API keys. It needs read access to albums, tags and assets, plus viewing and downloading assets. The app stores it encrypted.')}</p>
      <label for="acct-name">Name <small>{t('(optional, sonst der Name aus Immich)', '(optional, otherwise the name from Immich)')}</small></label>
      <input id="acct-name" bind:value={name} placeholder={editing?.user ?? ''} disabled={busy} />
      {#if error}<p class="failed" role="alert">{error}</p>{/if}
    </div>
    <footer>
      <button type="button" class="btn" onclick={() => editor.close()} disabled={busy}>{t('Abbrechen', 'Cancel')}</button>
      <button class="btn primary" disabled={busy}>{busy ? t('Prüfe…', 'Checking…') : t('Prüfen und speichern', 'Check and save')}</button>
    </footer>
  </form>
</dialog>

<dialog bind:this={remover} aria-labelledby="gone-title">
  {#if leaving}
    <div class="in">
      <h2 id="gone-title">{t(`${leaving.name} entfernen?`, `Remove ${leaving.name}?`)}</h2>
      {#if !affected.length}
        <p>{t('Von diesem Konto ist nichts auf einem Frame.', 'Nothing from this account is on a frame.')}</p>
      {:else}
        <p>{several
          ? t('Der nächste Sync löscht die Bilder dieses Kontos von den Frames:', 'The next sync deletes this account’s photos from the frames:')
          : t('Ohne Konto gibt es keinen Sync. Die Bilder bleiben auf den Frames, bis du wieder ein Konto hinzufügst und syncst:', 'Without an account there is no sync. The photos stay on the frames until you add an account again and sync:')}</p>
        <ul>{#each affected as x (x.frameId)}<li>{frameName(x.frameId)}: {photos(x.photos)}</li>{/each}</ul>
        {#if several}<p class="muted">{t('Was auch ein anderes zugeordnetes Konto hat, bleibt.', 'What another assigned account also has stays.')}</p>{/if}
      {/if}
      <p class="muted">{t('In Immich wird nichts gelöscht. Der API-Key und die Zuordnung dieses Kontos werden aus der App entfernt.', 'Nothing is deleted in Immich. The API key and this account’s assignment are removed from the app.')}</p>
    </div>
    <footer>
      <button class="btn" onclick={() => remover.close()}>{t('Abbrechen', 'Cancel')}</button>
      <button class="btn danger" onclick={remove}>{t('Konto entfernen', 'Remove account')}</button>
    </footer>
  {/if}
</dialog>

<style>
  .accts { list-style: none; margin: 0; padding: 0; }
  .acct { display: grid; grid-template-columns: 34px minmax(0, 1fr) auto; gap: 4px 16px; align-items: center; padding: 16px 18px; border-bottom: 1px solid var(--rule); }
  .acct.single { grid-template-columns: minmax(0, 1fr) auto; }
  .order { display: grid; justify-items: center; }
  .order button { all: unset; cursor: pointer; width: 30px; height: 22px; text-align: center; border-radius: 4px; color: var(--ink-2); }
  .order button:hover:not(:disabled) { background: var(--wall-2); color: var(--ink); }
  .order button:focus-visible { outline: 2px solid var(--brass); }
  .order button:disabled { opacity: .25; cursor: default; }
  .name { font-family: var(--display); font-size: 20px; line-height: 1.2; }
  .where { color: var(--ink-2); font-size: 14px; overflow-wrap: anywhere; }
  .state { font-size: 14px; margin-top: 4px; }
  .btns { display: flex; gap: 8px; }
  .empty { padding: 22px 24px 8px; }
  .empty p { margin: 0 0 10px; }
  .foot { display: flex; gap: 16px; align-items: center; padding: 14px 18px; }
  .foot .hint { margin: 0; }
  .foot .btn { flex: none; }
  label small { font-weight: 400; color: var(--ink-2); }
  .failed { margin: 16px 0 0; padding: 10px 12px; border-radius: 6px; border: 1px solid var(--del); color: var(--del); font-size: 14px; }
  dialog ul { margin: 12px 0; padding-left: 20px; }
</style>
