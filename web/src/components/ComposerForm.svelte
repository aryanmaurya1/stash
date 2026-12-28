<script lang="ts">
  import { onDestroy, untrack } from 'svelte';
  import {
    createItemWithProgress,
    renderMarkdownPreview,
    UnauthorizedError,
    type UploadHandle,
  } from '../lib/api';
  import { formatSize, handleTabKey } from '../lib/format';
  import { enhanceMarkdown } from '../lib/markdown';

  export type ComposerMode = 'snippet' | 'note' | 'secret' | 'file';

  export interface StagedEntry {
    file: File;
    path: string;
    customName: string;
    thumbUrl: string;
  }

  interface Props {
    maxUploadBytes: number;
    maxUploadMB: number;
    initialTitle?: string;
    initialBody?: string;
    onSaved: () => void;
    onUnauthorized: () => void;
    onNotify: (msg: string) => void;
    onClose?: () => void;
  }

  let {
    maxUploadBytes,
    maxUploadMB,
    initialTitle = '',
    initialBody = '',
    onSaved,
    onUnauthorized,
    onNotify,
    onClose,
  }: Props = $props();

  let mode = $state<ComposerMode>('snippet');
  let title = $state(untrack(() => initialTitle));
  let body = $state(untrack(() => initialBody));
  let tags = $state('');
  let ttl = $state('never');
  let burn = $state(false);
  let groupAsBundle = $state(true);

  let mdTab = $state<'write' | 'preview'>('write');
  let mdHtml = $state('');
  let renderingMd = $state(false);

  let folderName = $state<string | null>(null);
  let entries = $state<StagedEntry[]>([]);
  let dragOver = $state(false);

  let saving = $state(false);
  let progress = $state(0);
  let progressLabel = $state('');
  let error = $state('');
  let activeUpload = $state<UploadHandle | null>(null);

  let fileInputEl = $state<HTMLInputElement | null>(null);
  let dirInputEl = $state<HTMLInputElement | null>(null);

  const totalStagedBytes = $derived(entries.reduce((sum, e) => sum + e.file.size, 0));

  // Closing the composer only hides it while there is something to lose, so the parent asks first.
  export function status(): 'empty' | 'draft' | 'saving' {
    if (saving) return 'saving';
    return title.trim() || body.trim() || tags.trim() || entries.length ? 'draft' : 'empty';
  }

  function reset() {
    title = '';
    body = '';
    tags = '';
    burn = false;
    ttl = 'never';
    mdTab = 'write';
    error = '';
    clearStaged();
  }

  const placeholders: Record<ComposerMode, string> = {
    snippet: 'Paste text, a command, config, or Ctrl+V an image...',
    note: 'Write Markdown (supports GFM tables, code blocks, - [ ] tasks)...',
    secret: 'Paste a password, API key, or private token (masked in feed)...',
    file: '',
  };

  function revokeThumbs(list: StagedEntry[]) {
    for (const en of list) {
      if (en.thumbUrl) URL.revokeObjectURL(en.thumbUrl);
    }
  }

  onDestroy(() => {
    revokeThumbs(entries);
  });

  function makeEntry(file: File, relPath?: string): StagedEntry {
    const isImg = Boolean(file.type && file.type.startsWith('image/'));
    return {
      file,
      path: relPath || file.name,
      customName: file.name,
      thumbUrl: isImg ? URL.createObjectURL(file) : '',
    };
  }

  function busy(): boolean {
    if (saving) onNotify('Wait for the current upload to finish');
    return saving;
  }

  /** Adds files to the entry. Returns false if nothing was added. */
  export function stageFiles(files: File[]): boolean {
    if (!files.length || busy()) return false;
    mode = 'file';
    error = '';
    const incoming = files.map((f) => makeEntry(f, f.name));
    if (folderName) {
      revokeThumbs(entries);
      folderName = null;
      entries = incoming;
    } else {
      const wasSingle = entries.length <= 1;
      entries = [...entries, ...incoming];
      if (wasSingle && entries.length > 1) {
        groupAsBundle = true;
      }
    }
    return true;
  }

  export function stageFolder(name: string, items: { file: File; path: string }[]): boolean {
    if (!items.length || busy()) return false;
    mode = 'file';
    error = '';
    revokeThumbs(entries);
    folderName = name;
    entries = items.map((it) => ({
      file: it.file,
      path: it.path,
      customName: it.file.name,
      thumbUrl: '',
    }));
    return true;
  }

  function clearStaged() {
    revokeThumbs(entries);
    entries = [];
    folderName = null;
    if (fileInputEl) fileInputEl.value = '';
    if (dirInputEl) dirInputEl.value = '';
  }

  function removeEntry(idx: number) {
    const target = entries[idx];
    if (target?.thumbUrl) URL.revokeObjectURL(target.thumbUrl);
    entries = entries.filter((_, i) => i !== idx);
  }

  async function switchMdTab(next: 'write' | 'preview') {
    mdTab = next;
    if (next === 'preview') {
      renderingMd = true;
      try {
        mdHtml = await renderMarkdownPreview(body);
      } catch (err) {
        if (err instanceof UnauthorizedError) {
          onUnauthorized();
          return;
        }
        error = err instanceof Error ? err.message : String(err);
      } finally {
        renderingMd = false;
      }
    }
  }

  function readAllDirEntries(reader: FileSystemDirectoryReader): Promise<FileSystemEntry[]> {
    return new Promise((resolve, reject) => {
      const out: FileSystemEntry[] = [];
      function step() {
        reader.readEntries((batch) => {
          if (batch.length) {
            out.push(...batch);
            step();
          } else {
            resolve(out);
          }
        }, reject);
      }
      step();
    });
  }

  async function walkFsEntry(
    entry: FileSystemEntry,
    prefix: string,
    out: { file: File; path: string }[]
  ) {
    if (entry.isFile) {
      const file = await new Promise<File>((res, rej) =>
        (entry as FileSystemFileEntry).file(res, rej)
      );
      out.push({ file, path: prefix + entry.name });
    } else if (entry.isDirectory) {
      const children = await readAllDirEntries((entry as FileSystemDirectoryEntry).createReader());
      for (const child of children) {
        await walkFsEntry(child, `${prefix}${entry.name}/`, out);
      }
    }
  }

  export async function handleDataTransfer(dt: DataTransfer | null): Promise<boolean> {
    if (!dt) return false;
    const rawItems = Array.from(dt.items || [])
      .map((it) => it.webkitGetAsEntry?.())
      .filter((e): e is FileSystemEntry => Boolean(e));

    if (rawItems.length === 1 && rawItems[0].isDirectory) {
      const collected: { file: File; path: string }[] = [];
      await walkFsEntry(rawItems[0], '', collected);
      return stageFolder(rawItems[0].name, collected);
    }
    if (rawItems.length > 0) {
      const collected: { file: File; path: string }[] = [];
      for (const it of rawItems) {
        await walkFsEntry(it, '', collected);
      }
      return stageFiles(collected.map((c) => c.file));
    }
    return stageFiles(Array.from(dt.files || []));
  }

  function appendMeta(fd: FormData) {
    if (tags.trim()) fd.set('tags', tags.trim());
    if (ttl && ttl !== 'never') fd.set('ttl', ttl);
    if (burn) fd.set('burn', '1');
  }

  async function handleSubmit(e: SubmitEvent) {
    e.preventDefault();
    if (saving) return;
    error = '';

    const limitBytes = maxUploadBytes || 100 * 1024 * 1024;
    const limitMB = maxUploadMB || 100;
    const jobs: { fd: FormData; file?: File }[] = [];

    if (mode === 'file') {
      if (!entries.length) {
        error = 'Choose, drop, or paste at least one file or folder.';
        return;
      }
      if (folderName) {
        if (totalStagedBytes > limitBytes) {
          error = `Folder (${formatSize(totalStagedBytes)}) exceeds ${limitMB} MB limit.`;
          return;
        }
        const fd = new FormData();
        fd.set('type', 'folder');
        fd.set('title', title.trim());
        fd.set('name', folderName);
        appendMeta(fd);
        for (const en of entries) {
          fd.append('paths', en.path);
          fd.append('files', en.file, en.customName.trim() || en.file.name);
        }
        jobs.push({ fd });
      } else if (entries.length > 1 && groupAsBundle) {
        if (totalStagedBytes > limitBytes) {
          error = `Bundle (${formatSize(totalStagedBytes)}) exceeds ${limitMB} MB limit.`;
          return;
        }
        const fd = new FormData();
        fd.set('type', 'bundle');
        fd.set('title', title.trim());
        appendMeta(fd);
        for (const en of entries) {
          const fname = en.customName.trim() || en.file.name;
          fd.append('names', fname);
          fd.append('files', en.file, fname);
        }
        jobs.push({ fd });
      } else {
        for (const en of entries) {
          const fname = en.customName.trim() || en.file.name;
          if (en.file.size > limitBytes) {
            error = `${fname} (${formatSize(en.file.size)}) exceeds ${limitMB} MB limit.`;
            return;
          }
          const fd = new FormData();
          fd.set('type', 'file');
          fd.set('title', entries.length === 1 ? title.trim() : '');
          appendMeta(fd);
          fd.set('file', en.file, fname);
          jobs.push({ fd, file: en.file });
        }
      }
    } else {
      if (!body.trim()) {
        error = 'Enter text before saving.';
        mdTab = 'write';
        return;
      }
      const fd = new FormData();
      fd.set('type', mode);
      fd.set('title', title.trim());
      fd.set('body', body);
      appendMeta(fd);
      jobs.push({ fd });
    }

    saving = true;
    let saved = 0;
    progress = 0;
    progressLabel = 'Encrypting & uploading...';

    try {
      for (let i = 0; i < jobs.length; i++) {
        const handle = createItemWithProgress(jobs[i].fd, (loaded, total) => {
          const frac = total > 0 ? loaded / total : 0;
          const overall = (i + frac) / jobs.length;
          progress = overall;
          const pct = Math.round(overall * 100);
          progressLabel =
            jobs.length > 1
              ? `Uploading ${i + 1}/${jobs.length} · ${pct}%`
              : `Uploading · ${pct}% (${formatSize(loaded)} / ${formatSize(total)})`;
        });
        activeUpload = handle;
        await handle.promise;
        activeUpload = null;
        saved++;
        // Drop what is stored already, so that a retry after an error does not upload it again.
        const { file } = jobs[i];
        if (file) removeEntry(entries.findIndex((en) => en.file === file));
      }
      saving = false;
      reset();
      onNotify('Saved to stash');
      onSaved();
      onClose?.();
    } catch (err) {
      activeUpload = null;
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      error = err instanceof Error ? err.message : String(err);
      if (saved > 0) {
        error = `Saved ${saved} of ${jobs.length} files; the rest are still listed here. ${error}`;
        onSaved();
      }
    } finally {
      saving = false;
    }
  }
</script>

<form class="composer" onsubmit={handleSubmit}>
  <div class="composer-top">
    <span class="composer-title">New Entry</span>
    {#if onClose}
      <button type="button" class="icon-btn" onclick={onClose} aria-label="Close composer" title="Close">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
          <line x1="18" y1="6" x2="6" y2="18" />
          <line x1="6" y1="6" x2="18" y2="18" />
        </svg>
      </button>
    {/if}
  </div>

  <fieldset class="fields" disabled={saving}>
    <div class="type-seg" role="tablist" aria-label="Entry type">
      {#each (['snippet', 'note', 'secret', 'file'] as const) as t}
        <button
          type="button"
          role="tab"
          aria-selected={mode === t}
          class:active={mode === t}
          onclick={() => {
            mode = t;
            error = '';
          }}
        >
          {t.charAt(0).toUpperCase() + t.slice(1)}
        </button>
      {/each}
    </div>

    <input
      bind:value={title}
      type="text"
      maxlength="200"
      placeholder="Title (optional)"
      aria-label="Title"
    />

    {#if mode === 'file'}
      <div
        class="dropzone"
        class:over={dragOver}
        role="region"
        aria-label="File upload dropzone"
        ondragenter={(e) => {
          e.preventDefault();
          dragOver = true;
        }}
        ondragover={(e) => {
          e.preventDefault();
          dragOver = true;
        }}
        ondragleave={(e) => {
          e.preventDefault();
          dragOver = false;
        }}
        ondrop={async (e) => {
          e.preventDefault(); // tells the page-wide drop handler that the files are taken
          dragOver = false;
          await handleDataTransfer(e.dataTransfer);
        }}
      >
        <svg class="drop-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" />
          <polyline points="17 8 12 3 7 8" />
          <line x1="12" y1="3" x2="12" y2="15" />
        </svg>
        <span class="drop-hint">Drop files/folders or paste image (max {maxUploadMB} MB)</span>
        <div class="pick-row">
          <button type="button" onclick={() => fileInputEl?.click()}>
            {!folderName && entries.length > 0 ? 'Add files' : 'Choose files'}
          </button>
          <button type="button" onclick={() => dirInputEl?.click()}>
            Choose folder
          </button>
        </div>

        <input
          bind:this={fileInputEl}
          type="file"
          multiple
          hidden
          onchange={(e) => {
            const list = (e.currentTarget as HTMLInputElement).files;
            if (list?.length) stageFiles(Array.from(list));
            (e.currentTarget as HTMLInputElement).value = '';
          }}
        />
        <input
          bind:this={dirInputEl}
          type="file"
          webkitdirectory
          hidden
          onchange={(e) => {
            const list = Array.from((e.currentTarget as HTMLInputElement).files || []);
            if (list.length) {
              const root = list[0].webkitRelativePath.split('/')[0] || 'folder';
              stageFolder(
                root,
                list.map((f) => ({ file: f, path: f.webkitRelativePath }))
              );
            }
            (e.currentTarget as HTMLInputElement).value = '';
          }}
        />
      </div>

      {#if entries.length > 0}
        <div class="staged-box">
          {#if folderName}
            <div class="staged-folder mono">
              {folderName}/ — {entries.length} file{entries.length === 1 ? '' : 's'} ({formatSize(totalStagedBytes)}) -> {folderName}.zip
            </div>
          {:else}
            <ul class="staged-list">
              {#each entries.slice(0, 6) as en, idx}
                <li>
                  {#if en.thumbUrl}
                    <img class="staged-thumb" src={en.thumbUrl} alt="" />
                  {/if}
                  <div class="staged-meta">
                    <input
                      bind:value={en.customName}
                      type="text"
                      aria-label="Filename"
                      oninput={() => {
                        en.path = en.customName.trim() || en.file.name;
                      }}
                    />
                    <span class="mono">{formatSize(en.file.size)}</span>
                  </div>
                  <button
                    type="button"
                    class="icon-btn danger"
                    onclick={() => removeEntry(idx)}
                    aria-label="Remove file"
                    title="Remove"
                  >
                    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                      <line x1="18" y1="6" x2="6" y2="18" />
                      <line x1="6" y1="6" x2="18" y2="18" />
                    </svg>
                  </button>
                </li>
              {/each}
            </ul>
            {#if entries.length > 6}
              <div class="staged-more mono">+{entries.length - 6} more ({formatSize(totalStagedBytes)} total)</div>
            {/if}
            {#if entries.length > 1}
              <label class="chk-row">
                <input type="checkbox" bind:checked={groupAsBundle} />
                <span>Group files in a single bundle card</span>
              </label>
            {/if}
          {/if}
          <button type="button" class="clear-btn" onclick={clearStaged}>Clear selection</button>
        </div>
      {/if}
    {:else}
      {#if mode === 'note'}
        <div class="note-bar">
          <div class="mode-tabs" role="group" aria-label="Markdown mode">
            <button
              type="button"
              class:active={mdTab === 'write'}
              onclick={() => switchMdTab('write')}
            >
              Write
            </button>
            <button
              type="button"
              class:active={mdTab === 'preview'}
              onclick={() => switchMdTab('preview')}
            >
              Preview
            </button>
          </div>
          <span class="note-hint">GFM & `- [ ]` checklists</span>
        </div>
      {/if}

      {#if mode === 'note' && mdTab === 'preview'}
        <div class="md-preview md" use:enhanceMarkdown={{ html: mdHtml }}>
          {#if renderingMd}
            <span class="note-hint">Rendering...</span>
          {:else if mdHtml}
            {@html mdHtml}
          {:else}
            <span class="note-hint">Nothing to preview</span>
          {/if}
        </div>
      {:else}
        <textarea
          bind:value={body}
          class="mono"
          rows="6"
          placeholder={placeholders[mode]}
          aria-label="Content"
          onkeydown={(e) => {
            handleTabKey(e, (v) => (body = v));
            if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
              e.preventDefault();
              (e.currentTarget as HTMLTextAreaElement).form?.requestSubmit();
            }
          }}
        ></textarea>
      {/if}
    {/if}

    <input
      bind:value={tags}
      type="text"
      maxlength="200"
      placeholder="Tags (e.g. ssh, prod, homelab)"
      aria-label="Tags"
    />

    <div class="lifecycle-row">
      <select bind:value={ttl} aria-label="Auto-expire TTL">
        <option value="never">Never expire</option>
        <option value="15m">Expire in 15m</option>
        <option value="1h">Expire in 1h</option>
        <option value="24h">Expire in 24h</option>
        <option value="7d">Expire in 7d</option>
      </select>
      <label class="burn-toggle" class:active={burn}>
        <input type="checkbox" bind:checked={burn} />
        <span>Burn 1st read</span>
      </label>
    </div>
  </fieldset>
  {#if saving}
    <div class="upload-box">
      <div class="upload-head">
        <span class="mono">{progressLabel}</span>
        {#if activeUpload}
          <button type="button" class="btn-danger-outline" onclick={() => activeUpload?.abort()}>
            Cancel
          </button>
        {/if}
      </div>
      <progress max="1" value={progress}></progress>
    </div>
  {/if}

  {#if error}
    <div class="err-box" role="alert">{error}</div>
  {/if}

  {#if onClose && status() === 'draft'}
    <button
      type="button"
      class="clear-btn"
      onclick={() => {
        reset();
        onClose();
      }}
    >
      Discard draft
    </button>
  {/if}
  <button type="submit" class="btn-primary submit-btn" disabled={saving}>
    {saving ? 'Encrypting & saving...' : 'Save to stash'}
  </button>
</form>

<style>
  .fields {
    display: flex;
    flex-direction: column;
    gap: 10px;
    min-width: 0;
    margin: 0;
    padding: 0;
    border: none;
  }
  .composer {
    display: flex;
    flex-direction: column;
    gap: 10px;
  }
  .composer-top {
    display: flex;
    align-items: center;
    justify-content: space-between;
  }
  .composer-title {
    font-size: 14px;
    font-weight: 600;
  }
  .type-seg {
    display: grid;
    grid-template-columns: repeat(4, 1fr);
    border: 1px solid var(--border);
    border-radius: 6px;
    overflow: hidden;
  }
  .type-seg button {
    border: none;
    border-radius: 0;
    padding: 7px 4px;
    font-size: 12px;
    font-weight: 500;
  }
  .type-seg button + button {
    border-left: 1px solid var(--border);
  }
  .type-seg button.active {
    background: var(--blue);
    color: #fff;
  }
  .note-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }
  .mode-tabs {
    display: inline-flex;
    border: 1px solid var(--border);
    border-radius: 6px;
    overflow: hidden;
  }
  .mode-tabs button {
    border: none;
    border-radius: 0;
    min-height: 28px;
    padding: 4px 10px;
    font-size: 12px;
  }
  .mode-tabs button + button {
    border-left: 1px solid var(--border);
  }
  .mode-tabs button.active {
    background: var(--blue);
    color: #fff;
  }
  .note-hint {
    font-size: 11px;
    color: var(--muted);
  }
  .md-preview {
    min-height: 132px;
    max-height: 280px;
    overflow-y: auto;
    padding: 10px 12px;
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
  }
  .dropzone {
    border: 1px dashed var(--border);
    border-radius: 6px;
    background: var(--bg);
    padding: 16px 12px;
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 8px;
    text-align: center;
  }
  .dropzone.over {
    border-color: var(--blue);
  }
  .drop-icon {
    width: 24px;
    height: 24px;
    color: var(--muted);
  }
  .drop-hint {
    font-size: 12px;
    color: var(--muted);
  }
  .pick-row {
    display: flex;
    gap: 8px;
    flex-wrap: wrap;
    justify-content: center;
  }
  .staged-box {
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 10px;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .staged-folder,
  .staged-more {
    color: var(--muted);
    word-break: break-all;
  }
  .staged-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .staged-list li {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .staged-thumb {
    width: 34px;
    height: 34px;
    object-fit: cover;
    border-radius: 4px;
    border: 1px solid var(--border);
    flex-shrink: 0;
  }
  .staged-meta {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .staged-meta input {
    padding: 4px 7px;
    font-size: 12px;
  }
  .staged-meta span {
    color: var(--muted);
    font-size: 11px;
  }
  .chk-row {
    display: flex;
    align-items: center;
    gap: 7px;
    font-size: 12px;
    color: var(--muted);
    cursor: pointer;
  }
  .chk-row input {
    width: 15px;
    height: 15px;
    margin: 0;
    accent-color: var(--blue);
  }
  .clear-btn {
    align-self: flex-start;
    font-size: 12px;
  }
  .lifecycle-row {
    display: grid;
    grid-template-columns: 1fr auto;
    gap: 8px;
    align-items: stretch;
  }
  .burn-toggle {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 0 10px;
    border: 1px solid var(--border);
    border-radius: 6px;
    background: var(--bg);
    font-size: 12px;
    color: var(--muted);
    cursor: pointer;
    user-select: none;
  }
  .burn-toggle.active {
    border-color: var(--red);
    color: var(--red);
    background: rgba(239, 68, 68, 0.1);
  }
  .burn-toggle input {
    width: 14px;
    height: 14px;
    margin: 0;
    accent-color: var(--red);
  }
  .upload-box {
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 8px 10px;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .upload-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    font-size: 11px;
    color: var(--muted);
  }
  .err-box {
    color: var(--red);
    background: rgba(239, 68, 68, 0.12);
    border: 1px solid rgba(239, 68, 68, 0.3);
    border-radius: 6px;
    padding: 8px 10px;
    font-size: 12px;
  }
  .submit-btn {
    width: 100%;
  }
</style>
