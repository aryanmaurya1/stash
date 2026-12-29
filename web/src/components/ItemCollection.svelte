<script lang="ts">
  import { onDestroy, onMount, untrack } from 'svelte';
  import {
    bundleFileDownloadUrl,
    bundleFilePreviewUrl,
    bundleFileThumbUrl,
    bundleFileZipEntryUrl,
    bundleFileZipUrl,
    fetchFileText,
    fetchItem,
    fetchItemBody,
    fetchTextPreview,
    fetchZipEntries,
    itemDownloadUrl,
    itemPreviewUrl,
    itemThumbUrl,
    itemZipEntryUrl,
    itemZipUrl,
    togglePin,
    toggleTask,
    UnauthorizedError,
    type BundleFile,
    type MediaKind,
    type VaultItem,
    type ZipEntry,
  } from '../lib/api';
  import {
    copyToClipboard,
    formatAgo,
    formatSize,
    formatTTLLeft,
    isTTLUrgent,
  } from '../lib/format';
  import { enhanceMarkdown } from '../lib/markdown';
  import type { LightboxImage } from './LightboxModal.svelte';
  import Thumbnail from './Thumbnail.svelte';

  export type BurnConfirmIntent =
    | { item: VaultItem; kind: 'reveal' }
    | { item: VaultItem; kind: 'copy' }
    | { item: VaultItem; kind: 'download'; url: string };

  interface Props {
    items: VaultItem[];
    viewMode: 'grid' | 'table';
    activeTag: string;
    onSelectTag: (tag: string) => void;
    onEdit: (item: VaultItem) => void;
    onConfirmDelete: (item: VaultItem) => void;
    onConfirmBurn: (intent: BurnConfirmIntent) => void;
    onOpenQR: (item: VaultItem) => void;
    onOpenShare: (item: VaultItem) => void;
    onOpenLightbox: (images: LightboxImage[], index: number) => void;
    onRefresh: () => void;
    onUnauthorized: () => void;
    onNotify: (msg: string) => void;
  }

  let {
    items,
    viewMode,
    activeTag,
    onSelectTag,
    onEdit,
    onConfirmDelete,
    onConfirmBurn,
    onOpenQR,
    onOpenShare,
    onOpenLightbox,
    onRefresh,
    onUnauthorized,
    onNotify,
  }: Props = $props();

  let revealedSecrets = $state<
    Record<number, { text: string; secondsLeft: number; burned: boolean }>
  >({});
  let expandedLong = $state<Record<number, boolean>>({});
  // Full versions of the expanded items that the list has only a preview of.
  let fullItems = $state<Record<number, VaultItem>>({});
  let expandedRows = $state<Record<number, boolean>>({});

  // Images a bundle shows before "Show all".
  const GALLERY_PREVIEW = 6;
  let expandedGalleries = $state<Record<number, boolean>>({});
  let copiedKey = $state('');
  let copyTimer: ReturnType<typeof setTimeout> | null = null;
  let busyKey = $state('');

  let textPreviews = $state<
    Record<string, { open: boolean; loading: boolean; text: string; error: string }>
  >({});
  let pdfPreviews = $state<Record<string, boolean>>({});
  let mediaPreviews = $state<Record<string, boolean>>({});
  let zipPreviews = $state<
    Record<
      string,
      { open: boolean; loading: boolean; entries: ZipEntry[]; truncated: boolean; error: string }
    >
  >({});

  let secretInterval: ReturnType<typeof setInterval> | null = null;

  function getColumnCount(): number {
    if (typeof window === 'undefined') return 1;
    if (window.innerWidth >= 1024) return 3;
    if (window.innerWidth >= 640) return 2;
    return 1;
  }

  let columnCount = $state(getColumnCount());

  function estimateCardHeight(it: VaultItem): number {
    let h = 132;
    if (it.tags?.length) h += 28;
    if (it.burnAfterRead) return h + 68;
    if (it.type === 'secret') return h + 52;
    if (it.type === 'file') {
      if (it.mediaKind === 'image') return h + 178;
      if (it.mediaKind === 'video') return h + 210;
      if (it.mediaKind === 'audio') return h + 54;
      if (it.mediaKind === 'pdf' || it.mediaKind === 'text' || it.isZip) return h + 38;
      return h;
    }
    if (it.type === 'bundle') {
      const imgs = bundleImages(it).length;
      const others = bundleOtherFiles(it).length;
      if (imgs > 0) h += Math.ceil(Math.min(imgs, GALLERY_PREVIEW) / 3) * 130;
      if (imgs > GALLERY_PREVIEW) h += 34;
      if (others > 0) h += Math.min(185, others * 44) + (imgs > 0 ? 8 : 0);
      return h;
    }
    const text = it.preview ?? it.body ?? '';
    const lineCount = text ? text.split('\n').length : 1;
    const wrappedLines = Math.max(lineCount, Math.ceil(text.length / 44));
    h += Math.min(175, 24 + wrappedLines * 21);
    if (isLongContent(it)) h += 34;
    return h;
  }

  const masonryColumns = $derived.by(() => {
    const count = Math.max(1, columnCount);
    const cols: VaultItem[][] = Array.from({ length: count }, () => []);
    if (count === 1) {
      cols[0] = items;
      return cols;
    }
    const heights = new Array<number>(count).fill(0);
    for (const it of items) {
      let best = 0;
      for (let i = 1; i < count; i++) {
        if (heights[i] < heights[best]) best = i;
      }
      cols[best].push(it);
      heights[best] += estimateCardHeight(it) + 14;
    }
    return cols;
  });

  function maskAllSecrets() {
    const next: typeof revealedSecrets = {};
    for (const [k, val] of Object.entries(revealedSecrets)) {
      if (val.burned) {
        next[Number(k)] = val;
      }
    }
    revealedSecrets = next;
  }

  onMount(() => {
    secretInterval = setInterval(() => {
      const keys = Object.keys(revealedSecrets);
      if (!keys.length) return;
      let changed = false;
      const next = { ...revealedSecrets };
      for (const k of keys) {
        const id = Number(k);
        const cur = next[id];
        if (!cur || cur.burned) continue;
        if (cur.secondsLeft <= 1) {
          delete next[id];
          changed = true;
        } else {
          next[id] = { ...cur, secondsLeft: cur.secondsLeft - 1 };
          changed = true;
        }
      }
      if (changed) revealedSecrets = next;
    }, 1000);

    const onVis = () => {
      if (document.hidden) maskAllSecrets();
    };
    document.addEventListener('visibilitychange', onVis);

    const mqSm = window.matchMedia('(min-width: 640px)');
    const mqLg = window.matchMedia('(min-width: 1024px)');
    const syncColumns = () => {
      columnCount = mqLg.matches ? 3 : mqSm.matches ? 2 : 1;
    };
    syncColumns();
    mqSm.addEventListener('change', syncColumns);
    mqLg.addEventListener('change', syncColumns);

    return () => {
      if (secretInterval) clearInterval(secretInterval);
      document.removeEventListener('visibilitychange', onVis);
      mqSm.removeEventListener('change', syncColumns);
      mqLg.removeEventListener('change', syncColumns);
    };
  });

  onDestroy(() => {
    if (copyTimer) clearTimeout(copyTimer);
  });

  function markCopied(key: string, label = 'Copied to clipboard') {
    copiedKey = key;
    onNotify(label);
    if (copyTimer) clearTimeout(copyTimer);
    copyTimer = setTimeout(() => {
      copiedKey = '';
    }, 1500);
  }

  async function copyText(key: string, text: string, label?: string) {
    if (await copyToClipboard(text)) markCopied(key, label);
    else onNotify('Could not copy: the browser refused access to the clipboard');
  }

  function itemHeading(it: VaultItem): string {
    if (it.type === 'file') {
      return it.title ? `${it.title} · ${it.filename}` : it.filename;
    }
    if (it.type === 'bundle') {
      return it.title || it.filename || `${it.files?.length || 0} files`;
    }
    return it.title || 'Untitled';
  }

  function isLongContent(it: VaultItem): boolean {
    if (it.preview !== undefined) return true;
    const text = it.body || '';
    if (!text) return false;
    return text.length > 650 || text.split('\n').length > 12;
  }

  async function toggleLong(it: VaultItem) {
    const open = !expandedLong[it.id];
    if (open && it.preview !== undefined) {
      busyKey = `full:${it.id}`;
      try {
        fullItems = { ...fullItems, [it.id]: await fetchItem(it.id) };
      } catch (err) {
        if (err instanceof UnauthorizedError) {
          onUnauthorized();
          return;
        }
        onNotify(err instanceof Error ? err.message : 'Failed to load the full text');
        return;
      } finally {
        busyKey = '';
      }
    }
    expandedLong = { ...expandedLong, [it.id]: open };
  }

  // A refreshed list may hold changed items, so load the expanded ones again.
  $effect(() => {
    const listed = items;
    untrack(() => {
      for (const it of listed) {
        if (it.preview === undefined || !expandedLong[it.id]) continue;
        fetchItem(it.id)
          .then((full) => {
            if (items === listed) fullItems = { ...fullItems, [it.id]: full };
          })
          .catch((err) => {
            if (err instanceof UnauthorizedError) return onUnauthorized();
            // Better the current preview than text that may be out of date.
            if (items === listed) expandedLong = { ...expandedLong, [it.id]: false };
          });
      }
    });
  });

  /** Hides a revealed secret, for example because it was just edited. */
  export function hideRevealed(id: number) {
    const next = { ...revealedSecrets };
    delete next[id];
    revealedSecrets = next;
  }

  export async function executeBurnReveal(it: VaultItem) {
    busyKey = `reveal:${it.id}`;
    try {
      const text = await fetchItemBody(it.id, true);
      revealedSecrets = {
        ...revealedSecrets,
        [it.id]: { text, secondsLeft: 0, burned: true },
      };
      expandedRows = { ...expandedRows, [it.id]: true };
      onNotify('Revealed & permanently burned from server');
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      onNotify(err instanceof Error ? err.message : 'Item unavailable');
      onRefresh();
    } finally {
      busyKey = '';
    }
  }

  export async function executeBurnCopy(it: VaultItem) {
    busyKey = `copy:${it.id}`;
    try {
      const text = await fetchItemBody(it.id, true);
      if (await copyToClipboard(text)) {
        markCopied(`item:${it.id}`, 'Copied & burned from vault');
        setTimeout(onRefresh, 400);
        return;
      }
      // The server no longer has the text, so this page holds the only copy: show it.
      revealedSecrets = {
        ...revealedSecrets,
        [it.id]: { text, secondsLeft: 0, burned: true },
      };
      expandedRows = { ...expandedRows, [it.id]: true };
      onNotify('Could not copy. The burned text is shown below; copy it by hand');
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      onNotify(err instanceof Error ? err.message : 'Item unavailable');
      onRefresh();
    } finally {
      busyKey = '';
    }
  }

  async function handleRevealToggle(it: VaultItem) {
    const existing = revealedSecrets[it.id];
    if (existing) {
      if (!existing.burned) hideRevealed(it.id);
      return;
    }
    if (it.burnAfterRead) {
      onConfirmBurn({ item: it, kind: 'reveal' });
      return;
    }
    busyKey = `reveal:${it.id}`;
    try {
      const text = await fetchItemBody(it.id, false);
      revealedSecrets = {
        ...revealedSecrets,
        [it.id]: { text, secondsLeft: 30, burned: false },
      };
      expandedRows = { ...expandedRows, [it.id]: true };
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      onNotify(err instanceof Error ? err.message : 'Failed to decrypt secret');
    } finally {
      busyKey = '';
    }
  }

  async function handleCopyItem(it: VaultItem) {
    const key = `item:${it.id}`;
    // Only burned text is taken from the page. A secret on display may have been changed since.
    const revealed = revealedSecrets[it.id];
    if (revealed?.burned) {
      await copyText(key, revealed.text);
      return;
    }
    if (it.burnAfterRead) {
      onConfirmBurn({ item: it, kind: 'copy' });
      return;
    }
    busyKey = `copy:${it.id}`;
    try {
      const text = it.body !== undefined && it.type !== 'secret' ? it.body : await fetchItemBody(it.id, false);
      await copyText(key, text);
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      onNotify(err instanceof Error ? err.message : 'Failed to copy');
    } finally {
      busyKey = '';
    }
  }

  async function handleCopyPreviewUrl(key: string, url: string) {
    busyKey = key;
    try {
      await copyText(key, await fetchFileText(url), 'Copied file text');
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      onNotify(err instanceof Error ? err.message : 'Failed to copy text');
    } finally {
      busyKey = '';
    }
  }

  async function handlePin(it: VaultItem) {
    busyKey = `pin:${it.id}`;
    try {
      await togglePin(it.id);
      onNotify(it.pinned ? 'Unpinned' : 'Pinned to top');
      onRefresh();
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      onNotify(err instanceof Error ? err.message : 'Failed to update pin');
    } finally {
      busyKey = '';
    }
  }

  async function handleChecklistToggle(it: VaultItem, idx: number, revert: () => void) {
    try {
      await toggleTask(it.id, idx);
      onNotify('Checklist updated');
      onRefresh();
    } catch (err) {
      revert();
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      onNotify('Failed to update checklist');
    }
  }

  async function toggleTextPreview(key: string, url: string) {
    const cur = textPreviews[key];
    if (cur?.open) {
      textPreviews = { ...textPreviews, [key]: { ...cur, open: false } };
      return;
    }
    if (cur?.text) {
      textPreviews = { ...textPreviews, [key]: { ...cur, open: true } };
      return;
    }
    textPreviews = {
      ...textPreviews,
      [key]: { open: true, loading: true, text: '', error: '' },
    };
    try {
      const text = await fetchTextPreview(url);
      textPreviews = {
        ...textPreviews,
        [key]: { open: true, loading: false, text, error: '' },
      };
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      textPreviews = {
        ...textPreviews,
        [key]: {
          open: true,
          loading: false,
          text: '',
          error: err instanceof Error ? err.message : 'Preview unavailable',
        },
      };
    }
  }

  async function toggleZipPreview(key: string, url: string) {
    const cur = zipPreviews[key];
    if (cur?.open) {
      zipPreviews = { ...zipPreviews, [key]: { ...cur, open: false } };
      return;
    }
    if (cur?.entries?.length) {
      zipPreviews = { ...zipPreviews, [key]: { ...cur, open: true } };
      return;
    }
    zipPreviews = {
      ...zipPreviews,
      [key]: { open: true, loading: true, entries: [], truncated: false, error: '' },
    };
    try {
      const res = await fetchZipEntries(url);
      zipPreviews = {
        ...zipPreviews,
        [key]: {
          open: true,
          loading: false,
          entries: res.entries || [],
          truncated: Boolean(res.truncated),
          error: '',
        },
      };
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      zipPreviews = {
        ...zipPreviews,
        [key]: {
          open: true,
          loading: false,
          entries: [],
          truncated: false,
          error: err instanceof Error ? err.message : 'Archive unavailable',
        },
      };
    }
  }

  function collectAllLightboxImages(): LightboxImage[] {
    const out: LightboxImage[] = [];
    for (const it of items) {
      if (it.burnAfterRead) continue;
      if (it.type === 'file' && it.mediaKind === 'image') {
        out.push({
          previewUrl: itemPreviewUrl(it.id),
          downloadUrl: itemDownloadUrl(it.id),
          title: itemHeading(it),
          sizeLabel: formatSize(it.size),
        });
      } else if (it.type === 'bundle' && it.files?.length) {
        for (const bf of it.files) {
          if (bf.mediaKind === 'image') {
            out.push({
              previewUrl: bundleFilePreviewUrl(it.id, bf.id),
              downloadUrl: bundleFileDownloadUrl(it.id, bf.id),
              title: it.title ? `${it.title} · ${bf.filename}` : bf.filename,
              sizeLabel: formatSize(bf.size),
            });
          }
        }
      }
    }
    return out;
  }

  function openImageInLightbox(previewUrl: string) {
    const all = collectAllLightboxImages();
    const idx = Math.max(
      0,
      all.findIndex((img) => img.previewUrl === previewUrl)
    );
    if (all.length) onOpenLightbox(all, idx);
  }

  function bundleImages(it: VaultItem): BundleFile[] {
    return (it.files || []).filter((f) => f.mediaKind === 'image');
  }

  function bundleOtherFiles(it: VaultItem): BundleFile[] {
    return (it.files || []).filter((f) => f.mediaKind !== 'image');
  }

  function itemInfoSummary(it: VaultItem): string {
    if (it.type === 'bundle') {
      return `${it.files?.length || 0} files · ${formatSize(it.size)}`;
    }
    if (it.type === 'file') {
      return formatSize(it.size);
    }
    if (it.type === 'secret' || it.burnAfterRead) {
      return 'Encrypted';
    }
    return formatSize(it.size);
  }
</script>

{#snippet badgesBlock(it: VaultItem)}
  <span class={`badge ${it.type}`}>{it.type}</span>
  {#if it.type === 'bundle'}
    <span class="badge mono">{it.files?.length || 0} files · {formatSize(it.size)}</span>
  {:else if it.type === 'file'}
    <span class="badge mono">{formatSize(it.size)}</span>
  {/if}
  {#if it.pinned}
    <span class="pin-badge" title="Pinned" aria-label="Pinned">
      <svg viewBox="0 0 24 24" fill="currentColor" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
        <polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2" />
      </svg>
    </span>
  {/if}
  {#if it.burnAfterRead && !revealedSecrets[it.id]?.burned}
    <span class="badge urgent" title="Deleted immediately on first read or download">Burn on read</span>
  {/if}
  {#if it.expiresAt}
    <span
      class={`badge ${isTTLUrgent(it.expiresAt) ? 'urgent' : 'warn'}`}
      title={`Expires ${new Date(it.expiresAt).toLocaleString()}`}
    >
      {formatTTLLeft(it.expiresAt)}
    </span>
  {/if}
{/snippet}

{#snippet tagsBlock(it: VaultItem)}
  {#if it.tags?.length}
    <div class="tags-list">
      {#each it.tags as tg (tg)}
        <button
          type="button"
          class="tag-chip mono"
          class:active={activeTag === tg}
          onclick={(e) => {
            e.stopPropagation();
            onSelectTag(tg);
          }}
        >
          #{tg}
        </button>
      {/each}
    </div>
  {/if}
{/snippet}

{#snippet expandablePreview(
  key: string,
  kind: MediaKind,
  isZip: boolean,
  size: number,
  previewUrl: string,
  zipUrl: string,
  zipEntryFn: (name: string) => string,
  inlineMedia: boolean
)}
  {#if kind === 'video'}
    {#if inlineMedia}
      <div class="media-wrap">
        <!-- svelte-ignore a11y_media_has_caption -->
        <video src={previewUrl} controls preload="metadata" playsinline></video>
      </div>
    {:else}
      <div class="preview-toggle">
        <button
          type="button"
          class="toggle-bar"
          onclick={() => (mediaPreviews = { ...mediaPreviews, [key]: !mediaPreviews[key] })}
        >
          <span>{mediaPreviews[key] ? 'Hide video' : 'Play video'}</span>
        </button>
        {#if mediaPreviews[key]}
          <div class="media-wrap">
            <!-- svelte-ignore a11y_media_has_caption -->
            <video src={previewUrl} controls preload="metadata" playsinline></video>
          </div>
        {/if}
      </div>
    {/if}
  {:else if kind === 'audio'}
    {#if inlineMedia}
      <div class="media-wrap">
        <audio src={previewUrl} controls preload="metadata"></audio>
      </div>
    {:else}
      <div class="preview-toggle">
        <button
          type="button"
          class="toggle-bar"
          onclick={() => (mediaPreviews = { ...mediaPreviews, [key]: !mediaPreviews[key] })}
        >
          <span>{mediaPreviews[key] ? 'Hide audio' : 'Play audio'}</span>
        </button>
        {#if mediaPreviews[key]}
          <div class="media-wrap">
            <audio src={previewUrl} controls preload="metadata"></audio>
          </div>
        {/if}
      </div>
    {/if}
  {:else if kind === 'pdf'}
    <div class="preview-toggle">
      <button
        type="button"
        class="toggle-bar"
        onclick={() => (pdfPreviews = { ...pdfPreviews, [key]: !pdfPreviews[key] })}
      >
        <span>{pdfPreviews[key] ? 'Hide PDF preview' : `Preview PDF (${formatSize(size)})`}</span>
      </button>
      {#if pdfPreviews[key]}
        <iframe class="pdf-frame" src={previewUrl} title="PDF Preview"></iframe>
      {/if}
    </div>
  {:else if kind === 'text'}
    {@const tp = textPreviews[key]}
    <div class="preview-toggle">
      <button type="button" class="toggle-bar" onclick={() => toggleTextPreview(key, previewUrl)}>
        <span>{tp?.open ? 'Hide text preview' : 'Preview text'}</span>
      </button>
      {#if tp?.open}
        {#if tp.loading}
          <div class="preview-msg">Loading preview...</div>
        {:else if tp.error}
          <div class="preview-msg err">{tp.error}</div>
        {:else}
          <pre class="code-block mono">{tp.text}</pre>
        {/if}
      {/if}
    </div>
  {/if}

  {#if isZip}
    {@const zp = zipPreviews[key]}
    <div class="preview-toggle">
      <button type="button" class="toggle-bar" onclick={() => toggleZipPreview(key, zipUrl)}>
        <span>{zp?.open ? 'Hide archive (.zip)' : 'Browse archive (.zip)'}</span>
      </button>
      {#if zp?.open}
        {#if zp.loading}
          <div class="preview-msg">Inspecting archive...</div>
        {:else if zp.error}
          <div class="preview-msg err">{zp.error}</div>
        {:else if !zp.entries.length}
          <div class="preview-msg">Archive is empty.</div>
        {:else}
          <ul class="zip-list">
            {#each zp.entries as en (en.name)}
              <li>
                <span class="zip-name mono">{en.is_dir ? `[dir] ${en.name}` : en.name}</span>
                {#if !en.is_dir}
                  <span class="zip-acts">
                    <span class="mono muted-txt">{formatSize(en.size)}</span>
                    <a class="zip-dl" href={zipEntryFn(en.name)}>Download</a>
                  </span>
                {/if}
              </li>
            {/each}
          </ul>
          {#if zp.truncated}
            <div class="preview-msg">Showing first 500 entries.</div>
          {/if}
        {/if}
      {/if}
    </div>
  {/if}
{/snippet}

{#snippet bodyBlock(it: VaultItem)}
  {@const rev = revealedSecrets[it.id]}
  {#if it.damaged}
    <div class="burn-banner">
      <strong>Damaged:</strong>
      this item's encrypted text cannot be read. Restore it from a backup, or delete it.
    </div>
  {:else if it.burnAfterRead && !rev?.burned}
    <div class="burn-banner">
      <strong>Burn-after-reading:</strong>
      {it.type === 'file' || it.type === 'bundle' ? 'Downloading' : 'Revealing or copying'}
      permanently deletes this item and its encrypted payload.
    </div>
  {:else if rev?.burned}
    <div class="burn-banner consumed">
      <strong>Burned from server storage</strong> — copy now before leaving this page.
    </div>
    <pre class="code-block mono">{rev.text}</pre>
  {:else if it.type === 'snippet'}
    {@const long = isLongContent(it)}
    {@const open = Boolean(expandedLong[it.id])}
    {@const shown = (open && it.preview !== undefined && fullItems[it.id]) || it}
    <div class="collapsible" class:clamped={long && !open}>
      <pre class="code-block mono">{shown.body ?? shown.preview ?? ''}</pre>
    </div>
    {#if long}
      <button
        type="button"
        class="expand-link"
        disabled={busyKey === `full:${it.id}`}
        onclick={() => toggleLong(it)}
      >
        {busyKey === `full:${it.id}` ? 'Loading...' : open ? 'Show less' : 'Show more'}
      </button>
    {/if}
  {:else if it.type === 'note'}
    {@const long = isLongContent(it)}
    {@const open = Boolean(expandedLong[it.id])}
    {@const shown = (open && it.preview !== undefined && fullItems[it.id]) || it}
    <div class="collapsible" class:clamped={long && !open}>
      <div
        class="note-block md"
        use:enhanceMarkdown={{
          html: shown.html || '',
          partial: shown.preview !== undefined,
          interactiveTasks: !it.burnAfterRead,
          onToggleTask: (idx, _chk, revert) => handleChecklistToggle(it, idx, revert),
          onCopyCode: () => onNotify('Copied code block'),
        }}
      >
        {@html shown.html || ''}
      </div>
    </div>
    {#if long}
      <button
        type="button"
        class="expand-link"
        disabled={busyKey === `full:${it.id}`}
        onclick={() => toggleLong(it)}
      >
        {busyKey === `full:${it.id}` ? 'Loading...' : open ? 'Show less' : 'Show more'}
      </button>
    {/if}
  {:else if it.type === 'secret'}
    <div class="secret-box">
      <pre class="code-block mono">{rev ? rev.text : '••••••••••••••••'}</pre>
      {#if rev && !rev.burned}
        <span class="secret-timer mono">Auto-hides in {rev.secondsLeft}s</span>
      {/if}
    </div>
  {:else if it.type === 'file'}
    {#if it.mediaKind === 'image'}
      {@const prevUrl = itemPreviewUrl(it.id)}
      <button
        type="button"
        class="thumb-btn"
        onclick={() => openImageInLightbox(prevUrl)}
        aria-label={`Preview ${it.filename}`}
      >
        <Thumbnail src={itemThumbUrl(it.id)} alt={it.filename} />
      </button>
    {:else}
      {@render expandablePreview(
        `item:${it.id}`,
        it.mediaKind,
        it.isZip,
        it.size,
        itemPreviewUrl(it.id),
        itemZipUrl(it.id),
        (name) => itemZipEntryUrl(it.id, name),
        true
      )}
    {/if}
  {:else if it.type === 'bundle'}
    {@const imgs = bundleImages(it)}
    {@const otherFiles = bundleOtherFiles(it)}
    {#if imgs.length > 0}
      {@const allShown = Boolean(expandedGalleries[it.id])}
      <div class="bundle-gallery">
        {#each allShown ? imgs : imgs.slice(0, GALLERY_PREVIEW) as img (img.id)}
          {@const bPrev = bundleFilePreviewUrl(it.id, img.id)}
          <button
            type="button"
            class="gallery-item"
            onclick={() => openImageInLightbox(bPrev)}
            aria-label={`Preview ${img.filename}`}
            title={`${img.filename} · ${formatSize(img.size)}`}
          >
            <Thumbnail src={bundleFileThumbUrl(it.id, img.id)} alt={img.filename} square />
            <span class="gallery-cap mono">{img.filename}</span>
          </button>
        {/each}
      </div>
      {#if imgs.length > GALLERY_PREVIEW}
        <button
          type="button"
          class="expand-link"
          aria-expanded={allShown}
          onclick={() => (expandedGalleries = { ...expandedGalleries, [it.id]: !allShown })}
        >
          {allShown ? 'Show fewer images' : `Show all ${imgs.length} images`}
        </button>
      {/if}
    {/if}
    {#if otherFiles.length > 0}
      <ul class="bundle-files">
        {#each otherFiles as bf (bf.id)}
          {@const bfKey = `bf:${it.id}:${bf.id}`}
          {@const bfPrevUrl = bundleFilePreviewUrl(it.id, bf.id)}
          <li>
            <div class="bf-row">
              <span class="bf-name">{bf.filename}</span>
              <div class="bf-acts">
                <span class="mono muted-txt">{formatSize(bf.size)}</span>
                {#if bf.mediaKind === 'text'}
                  <button
                    type="button"
                    class="icon-btn"
                    class:copied={copiedKey === bfKey}
                    disabled={busyKey === bfKey}
                    onclick={() => handleCopyPreviewUrl(bfKey, bfPrevUrl)}
                    aria-label={`Copy ${bf.filename}`}
                    title={copiedKey === bfKey ? 'Copied!' : `Copy ${bf.filename}`}
                  >
                    {#if copiedKey === bfKey}
                      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round">
                        <polyline points="20 6 9 17 4 12" />
                      </svg>
                    {:else}
                      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                        <rect x="9" y="9" width="13" height="13" rx="2" ry="2" />
                        <path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" />
                      </svg>
                    {/if}
                  </button>
                {/if}
                <a
                  class="btn-link bf-dl"
                  href={bundleFileDownloadUrl(it.id, bf.id)}
                  title={`Download ${bf.filename}`}
                  aria-label={`Download ${bf.filename}`}
                >
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                    <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" />
                    <polyline points="7 10 12 15 17 10" />
                    <line x1="12" y1="15" x2="12" y2="3" />
                  </svg>
                </a>
              </div>
            </div>
            {@render expandablePreview(
              bfKey,
              bf.mediaKind,
              bf.isZip,
              bf.size,
              bfPrevUrl,
              bundleFileZipUrl(it.id, bf.id),
              (name) => bundleFileZipEntryUrl(it.id, bf.id, name),
              false
            )}
          </li>
        {/each}
      </ul>
    {/if}
  {/if}
{/snippet}

{#snippet actionButtons(it: VaultItem, iconOnly = false)}
  {@const rev = revealedSecrets[it.id]}
  {@const cKey = `item:${it.id}`}
  {#if it.damaged}
    <!-- nothing but Delete works -->
  {:else if it.type === 'file' || it.type === 'bundle'}
    {#if it.burnAfterRead}
      <button
        type="button"
        class:icon-btn={iconOnly}
        onclick={(e) => {
          e.stopPropagation();
          onConfirmBurn({ item: it, kind: 'download', url: itemDownloadUrl(it.id) });
        }}
        aria-label="Download and burn"
        title={it.type === 'bundle' ? 'Download all (.zip) & Burn' : 'Download & Burn'}
      >
        <svg class="btn-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
          <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" />
          <polyline points="7 10 12 15 17 10" />
          <line x1="12" y1="15" x2="12" y2="3" />
        </svg>
        {#if !iconOnly}
          <span>{it.type === 'bundle' ? 'Zip & Burn' : 'Download & Burn'}</span>
        {/if}
      </button>
    {:else}
      <a
        class="btn-link"
        class:icon-btn={iconOnly}
        href={itemDownloadUrl(it.id)}
        onclick={(e) => e.stopPropagation()}
        title={it.type === 'bundle' ? `Download all (.zip) · ${formatSize(it.size)}` : `Download (${formatSize(it.size)})`}
        aria-label={it.type === 'bundle' ? 'Download all as zip' : 'Download file'}
      >
        <svg class="btn-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
          <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" />
          <polyline points="7 10 12 15 17 10" />
          <line x1="12" y1="15" x2="12" y2="3" />
        </svg>
        {#if !iconOnly}
          <span>{it.type === 'bundle' ? 'Zip' : 'Download'}</span>
        {/if}
      </a>
      {#if it.type === 'file' && it.mediaKind === 'text'}
        {@const fKey = `fcopy:${it.id}`}
        <button
          type="button"
          class="icon-btn"
          class:copied={copiedKey === fKey}
          disabled={busyKey === fKey}
          onclick={(e) => {
            e.stopPropagation();
            handleCopyPreviewUrl(fKey, itemPreviewUrl(it.id));
          }}
          aria-label="Copy file text"
          title={copiedKey === fKey ? 'Copied!' : 'Copy file text'}
        >
          {#if copiedKey === fKey}
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round">
              <polyline points="20 6 9 17 4 12" />
            </svg>
          {:else}
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <rect x="9" y="9" width="13" height="13" rx="2" ry="2" />
              <path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" />
            </svg>
          {/if}
        </button>
      {/if}
    {/if}
  {:else}
    {#if it.type === 'secret' || (it.burnAfterRead && !rev?.burned)}
      <button
        type="button"
        class="icon-btn"
        class:active={Boolean(rev && !rev.burned)}
        disabled={busyKey === `reveal:${it.id}` || Boolean(rev?.burned)}
        onclick={(e) => {
          e.stopPropagation();
          handleRevealToggle(it);
        }}
        aria-label={rev && !rev.burned ? 'Hide secret' : it.burnAfterRead ? 'Reveal and burn' : 'Reveal secret'}
        title={rev && !rev.burned ? 'Hide' : it.burnAfterRead ? 'Reveal & Burn' : 'Reveal'}
      >
        {#if rev && !rev.burned}
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <path d="M17.94 17.94A10.07 10.07 0 0 1 12 20c-7 0-11-8-11-8a18.45 18.45 0 0 1 5.06-5.94M9.9 4.24A9.12 9.12 0 0 1 12 4c7 0 11 8 11 8a18.5 18.5 0 0 1-2.16 3.19m-6.72-1.07a3 3 0 1 1-4.24-4.24" />
            <line x1="1" y1="1" x2="23" y2="23" />
          </svg>
        {:else}
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z" />
            <circle cx="12" cy="12" r="3" />
          </svg>
        {/if}
      </button>
    {/if}

    <button
      type="button"
      class="icon-btn"
      class:copied={copiedKey === cKey}
      disabled={busyKey === `copy:${it.id}`}
      onclick={(e) => {
        e.stopPropagation();
        handleCopyItem(it);
      }}
      aria-label={it.burnAfterRead && !rev?.burned ? 'Copy and burn' : 'Copy to clipboard'}
      title={copiedKey === cKey ? 'Copied!' : it.burnAfterRead && !rev?.burned ? 'Copy & Burn' : 'Copy'}
    >
      {#if copiedKey === cKey}
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round">
          <polyline points="20 6 9 17 4 12" />
        </svg>
      {:else}
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
          <rect x="9" y="9" width="13" height="13" rx="2" ry="2" />
          <path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" />
        </svg>
      {/if}
    </button>
  {/if}

  {#if !rev?.burned && !it.damaged}
    <button
      type="button"
      class="icon-btn"
      onclick={(e) => {
        e.stopPropagation();
        onOpenQR(it);
      }}
      aria-label="Show QR code"
      title="QR Code"
    >
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
        <rect x="3" y="3" width="7" height="7" />
        <rect x="14" y="3" width="7" height="7" />
        <rect x="3" y="14" width="7" height="7" />
        <rect x="14" y="14" width="3" height="3" />
        <line x1="21" y1="14" x2="21" y2="14.01" />
        <line x1="21" y1="21" x2="21" y2="21.01" />
        <line x1="17" y1="21" x2="17" y2="21.01" />
      </svg>
    </button>

    <button
      type="button"
      class="icon-btn"
      onclick={(e) => {
        e.stopPropagation();
        onOpenShare(it);
      }}
      aria-label="Create share link"
      title="Share link"
    >
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
        <circle cx="18" cy="5" r="3" />
        <circle cx="6" cy="12" r="3" />
        <circle cx="18" cy="19" r="3" />
        <line x1="8.59" y1="13.51" x2="15.42" y2="17.49" />
        <line x1="15.41" y1="6.51" x2="8.59" y2="10.49" />
      </svg>
    </button>

    <button
      type="button"
      class="icon-btn"
      class:active={it.pinned}
      disabled={busyKey === `pin:${it.id}`}
      onclick={(e) => {
        e.stopPropagation();
        handlePin(it);
      }}
      aria-label={it.pinned ? 'Unpin item' : 'Pin item'}
      title={it.pinned ? 'Unpin' : 'Pin'}
    >
      <svg viewBox="0 0 24 24" fill={it.pinned ? 'currentColor' : 'none'} stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
        <polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2" />
      </svg>
    </button>

    {#if !it.burnAfterRead}
      <button
        type="button"
        class="icon-btn"
        onclick={(e) => {
          e.stopPropagation();
          onEdit(it);
        }}
        aria-label="Edit item"
        title="Edit"
      >
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
          <path d="M12 20h9" />
          <path d="M16.5 3.5a2.121 2.121 0 0 1 3 3L7 19l-4 1 1-4L16.5 3.5z" />
        </svg>
      </button>
    {/if}
  {/if}

  {#if !rev?.burned}
    <button
      type="button"
      class="icon-btn danger"
      onclick={(e) => {
        e.stopPropagation();
        onConfirmDelete(it);
      }}
      aria-label="Delete item"
      title="Delete"
    >
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
        <polyline points="3 6 5 6 21 6" />
        <path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6m3 0V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2" />
      </svg>
    </button>
  {/if}
{/snippet}

{#if viewMode === 'grid'}
  <div class="cards-masonry" style={`--masonry-cols: ${columnCount}`}>
    {#each masonryColumns as col, colIdx (colIdx)}
      <div class="masonry-col">
        {#each col as it (it.id)}
          <article
            class={`item-card type-${it.type}`}
            class:pinned={it.pinned}
            class:burn={it.burnAfterRead}
          >
            <div class="card-head">
              <div class="card-top-meta">
                <div class="badges-wrap">
                  {@render badgesBlock(it)}
                </div>
                <span
                  class="time-meta mono"
                  title={`Created ${new Date(it.createdAt).toLocaleString()}`}
                >
                  {formatAgo(it.createdAt)}{it.updatedAt > it.createdAt ? ' · edited' : ''}
                </span>
              </div>
              <h3 class="item-title" title={itemHeading(it)}>{itemHeading(it)}</h3>
            </div>

            {@render tagsBlock(it)}

            <div class="card-body">
              {@render bodyBlock(it)}
            </div>

            <div class="card-actions">
              {@render actionButtons(it, false)}
            </div>
          </article>
        {/each}
      </div>
    {/each}
  </div>
{:else}
  <div class="table-wrap">
    <table class="items-table">
      <colgroup>
        <col class="col-title" />
        <col class="col-type" />
        <col class="col-tags" />
        <col class="col-info" />
        <col class="col-created" />
        <col class="col-actions" />
      </colgroup>
      <thead>
        <tr>
          <th>Name</th>
          <th>Type</th>
          <th>Tags</th>
          <th>Details</th>
          <th>Created</th>
          <th class="th-actions">Actions</th>
        </tr>
      </thead>
      <tbody>
        {#each items as it (it.id)}
          {@const rowOpen = Boolean(expandedRows[it.id])}
          <tr
            class={`summary-row type-${it.type}`}
            class:pinned={it.pinned}
            class:burn={it.burnAfterRead}
            class:open={rowOpen}
            tabindex="0"
            aria-expanded={rowOpen}
            onclick={() => (expandedRows = { ...expandedRows, [it.id]: !rowOpen })}
            onkeydown={(e) => {
              if (e.key === 'Enter' || e.key === ' ') {
                e.preventDefault();
                expandedRows = { ...expandedRows, [it.id]: !rowOpen };
              }
            }}
          >
            <td>
              <div class="cell-name">
                <svg class="chev" class:open={rowOpen} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                  <polyline points="9 18 15 12 9 6" />
                </svg>
                {#if it.pinned}
                  <span class="pin-badge" title="Pinned" aria-label="Pinned">
                    <svg viewBox="0 0 24 24" fill="currentColor" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                      <polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2" />
                    </svg>
                  </span>
                {/if}
                <strong class="cell-truncate" title={itemHeading(it)}>{itemHeading(it)}</strong>
              </div>
            </td>
            <td>
              <span class={`badge ${it.type}`}>{it.type}</span>
            </td>
            <td>
              {#if it.tags?.length}
                <div class="table-tags">
                  {#each it.tags.slice(0, 2) as tg (tg)}
                    <button
                      type="button"
                      class="tag-chip table-tag mono"
                      class:active={activeTag === tg}
                      title={`#${tg}`}
                      onclick={(e) => {
                        e.stopPropagation();
                        onSelectTag(tg);
                      }}
                    >
                      #{tg}
                    </button>
                  {/each}
                  {#if it.tags.length > 2}
                    <span class="tag-more mono" title={it.tags.map((t) => `#${t}`).join(', ')}>
                      +{it.tags.length - 2}
                    </span>
                  {/if}
                </div>
              {:else}
                <span class="mono muted-txt">—</span>
              {/if}
            </td>
            <td>
              <div class="cell-info">
                {#if it.burnAfterRead && !revealedSecrets[it.id]?.burned}
                  <span class="badge urgent">Burn on read</span>
                {:else if it.expiresAt}
                  <span class={`badge ${isTTLUrgent(it.expiresAt) ? 'urgent' : 'warn'}`}>
                    {formatTTLLeft(it.expiresAt)}
                  </span>
                {:else}
                  <span class="mono muted-txt cell-truncate" title={itemInfoSummary(it)}>
                    {itemInfoSummary(it)}
                  </span>
                {/if}
              </div>
            </td>
            <td class="mono muted-txt" title={new Date(it.createdAt).toLocaleString()}>
              {formatAgo(it.createdAt)}
            </td>
            <td>
              <div class="table-actions">
                {@render actionButtons(it, true)}
              </div>
            </td>
          </tr>
          {#if rowOpen}
            <tr class={`detail-row type-${it.type}`} class:burn={it.burnAfterRead}>
              <td colspan="6" class="detail-td">
                <div class="table-detail-body">
                  {@render bodyBlock(it)}
                </div>
              </td>
            </tr>
          {/if}
        {/each}
      </tbody>
    </table>
  </div>
{/if}

<style>
  /* Responsive Balanced Masonry: 1 col mobile -> 2 col tablet -> 3 col desktop */
  .cards-masonry {
    display: grid;
    grid-template-columns: repeat(var(--masonry-cols, 1), minmax(0, 1fr));
    gap: 14px;
    align-items: start;
  }
  .masonry-col {
    display: flex;
    flex-direction: column;
    gap: 14px;
    min-width: 0;
  }
  /* Shared semantic accent per item type (used by cards and table rows) */
  .type-snippet {
    --type-accent: var(--blue);
  }
  .type-note {
    --type-accent: var(--green);
  }
  .type-secret {
    --type-accent: var(--amber);
  }
  .type-file,
  .type-bundle {
    --type-accent: var(--violet);
  }
  .burn {
    --type-accent: var(--red);
  }

  .item-card {
    --card-glow: color-mix(in srgb, var(--type-accent, var(--blue)) 12%, transparent);
    min-width: 0;
    background:
      radial-gradient(130% 90% at 0% 0%, var(--card-glow) 0%, transparent 60%),
      linear-gradient(
        160deg,
        var(--card-grad-start) 0%,
        var(--card-grad-mid) 52%,
        var(--card-grad-end) 100%
      );
    box-shadow: inset 0 1px 0 var(--card-shine), var(--card-shadow);
    border: 1px solid color-mix(in srgb, var(--type-accent, var(--blue)) 24%, var(--card-border));
    border-radius: 8px;
    padding: 14px;
    display: flex;
    flex-direction: column;
    gap: 10px;
    transition: border-color 0.15s ease;
  }
  .item-card:hover {
    border-color: color-mix(in srgb, var(--type-accent, var(--blue)) 58%, var(--card-border));
  }
  .item-card.pinned {
    border-color: color-mix(in srgb, var(--blue) 62%, var(--card-border));
  }
  .card-head {
    display: flex;
    flex-direction: column;
    gap: 6px;
    min-width: 0;
  }
  .card-top-meta {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    flex-wrap: wrap;
  }
  .badges-wrap {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px;
    min-width: 0;
  }
  .pin-badge {
    color: var(--amber);
    display: inline-flex;
    align-items: center;
    flex-shrink: 0;
  }
  .pin-badge svg {
    width: 13px;
    height: 13px;
  }
  .item-title {
    margin: 0;
    font-size: 15px;
    font-weight: 600;
    word-break: break-word;
    display: -webkit-box;
    line-clamp: 2;
    -webkit-line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }
  .time-meta {
    color: var(--muted);
    font-size: 11px;
    white-space: nowrap;
  }
  .tags-list {
    display: flex;
    flex-wrap: wrap;
    gap: 5px;
  }
  .tag-chip {
    min-height: 24px;
    padding: 2px 7px;
    font-size: 11px;
    border-radius: 999px;
    background: var(--bg);
    color: var(--muted);
  }
  .tag-chip.active {
    background: var(--blue);
    border-color: var(--blue);
    color: #fff;
  }
  .card-body {
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .card-body:empty {
    display: none;
  }
  .collapsible.clamped {
    max-height: 175px;
    overflow: hidden;
    position: relative;
  }
  .collapsible.clamped::after {
    content: '';
    position: absolute;
    left: 1px;
    right: 1px;
    bottom: 1px;
    height: 40px;
    border-radius: 0 0 6px 6px;
    background: linear-gradient(transparent, var(--bg));
    pointer-events: none;
  }
  .expand-link {
    align-self: flex-start;
    min-height: 26px;
    padding: 3px 9px;
    font-size: 12px;
    color: var(--blue);
  }
  .code-block {
    margin: 0;
    padding: 10px 12px;
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
    overflow-x: auto;
    white-space: pre-wrap;
    word-break: break-word;
    line-height: 1.5;
  }
  .note-block {
    padding: 10px 12px;
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
  }
  .secret-box {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }
  .secret-timer {
    color: var(--amber);
    font-size: 11px;
  }
  .burn-banner {
    padding: 10px 12px;
    border-radius: 6px;
    background: rgba(239, 68, 68, 0.1);
    border: 1px solid rgba(239, 68, 68, 0.3);
    color: var(--red);
    font-size: 12px;
  }
  .burn-banner.consumed {
    color: var(--amber);
    background: rgba(245, 158, 11, 0.12);
    border-color: rgba(245, 158, 11, 0.35);
  }
  .thumb-btn {
    padding: 0;
    border: 1px solid var(--border);
    border-radius: 6px;
    overflow: hidden;
    background: var(--bg);
    width: 100%;
  }
  .media-wrap video {
    width: 100%;
    max-height: 240px;
    border-radius: 6px;
    background: #000;
    display: block;
  }
  .media-wrap audio {
    width: 100%;
    display: block;
  }
  .preview-toggle {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .toggle-bar {
    align-self: flex-start;
    font-size: 12px;
    min-height: 30px;
    padding: 4px 10px;
  }
  .preview-msg {
    padding: 8px 10px;
    font-size: 12px;
    color: var(--muted);
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
  }
  .preview-msg.err {
    color: var(--red);
  }
  .pdf-frame {
    width: 100%;
    height: 360px;
    border: 1px solid var(--border);
    border-radius: 6px;
    background: var(--bg);
  }
  .zip-list {
    list-style: none;
    margin: 0;
    padding: 0;
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
    max-height: 220px;
    overflow-y: auto;
  }
  .zip-list li {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 6px 10px;
    border-bottom: 1px solid var(--border);
    font-size: 12px;
    flex-wrap: wrap;
  }
  .zip-list li:last-child {
    border-bottom: none;
  }
  .zip-name {
    word-break: break-all;
  }
  .zip-acts {
    display: inline-flex;
    align-items: center;
    gap: 8px;
  }
  .zip-dl {
    color: var(--blue);
    text-decoration: none;
    font-weight: 500;
  }
  .zip-dl:hover {
    text-decoration: underline;
  }
  .bundle-gallery {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(92px, 1fr));
    gap: 6px;
  }
  .gallery-item {
    padding: 0;
    display: flex;
    flex-direction: column;
    overflow: hidden;
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
  }
  .gallery-cap {
    font-size: 10px;
    color: var(--muted);
    padding: 3px 5px;
    width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    text-align: left;
  }
  .bundle-files {
    list-style: none;
    margin: 0;
    padding: 0;
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
    max-height: 185px;
    overflow-y: auto;
  }
  .bundle-files > li {
    padding: 7px 9px;
    border-bottom: 1px solid var(--border);
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .bundle-files > li:last-child {
    border-bottom: none;
  }
  .bf-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }
  .bf-name {
    font-size: 12px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    min-width: 0;
  }
  .bf-acts {
    display: flex;
    align-items: center;
    gap: 5px;
    flex-shrink: 0;
  }
  .bf-dl {
    padding: 5px 7px;
    min-height: 26px;
  }
  .bf-dl svg,
  .btn-svg {
    width: 14px;
    height: 14px;
    display: block;
    flex-shrink: 0;
  }
  .muted-txt {
    color: var(--muted);
  }
  .card-actions {
    margin-top: auto;
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: 5px;
    flex-wrap: wrap;
    padding-top: 10px;
    border-top: 1px solid var(--border);
  }
  .icon-btn.copied {
    color: var(--green);
    border-color: var(--green);
  }

  /* Fixed-column Table View: columns never shift or push other cells */
  .table-wrap {
    width: 100%;
    overflow-x: auto;
    -webkit-overflow-scrolling: touch;
    background: var(--surface);
    border: 1px solid var(--card-border);
    box-shadow: var(--card-shadow);
    border-radius: 8px;
  }
  .items-table {
    width: 100%;
    min-width: 960px;
    table-layout: fixed;
    border-collapse: collapse;
  }
  .items-table col.col-title {
    width: auto;
  }
  .items-table col.col-type {
    width: 104px;
  }
  .items-table col.col-tags {
    width: 190px;
  }
  .items-table col.col-info {
    width: 150px;
  }
  .items-table col.col-created {
    width: 108px;
  }
  .items-table col.col-actions {
    width: 264px;
  }
  .items-table th,
  .items-table .summary-row td {
    padding: 10px 12px;
    text-align: left;
    border-bottom: 1px solid var(--border);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    vertical-align: middle;
  }
  .items-table th {
    color: var(--muted);
    font-weight: 500;
    font-size: 12px;
    text-transform: uppercase;
    letter-spacing: 0.4px;
    background: var(--surface);
  }
  .items-table th.th-actions {
    text-align: right;
  }
  .summary-row {
    cursor: pointer;
    background-color: color-mix(in srgb, var(--type-accent, var(--blue)) 7%, var(--surface));
    transition: background-color 0.12s ease;
  }
  .summary-row td:first-child {
    background-image: linear-gradient(
      90deg,
      color-mix(in srgb, var(--type-accent, var(--blue)) 13%, transparent) 0%,
      transparent 95%
    );
    box-shadow: inset 3px 0 0 color-mix(in srgb, var(--type-accent, var(--blue)) 62%, transparent);
  }
  .summary-row:hover {
    background-color: color-mix(in srgb, var(--type-accent, var(--blue)) 13%, var(--surface));
  }
  .summary-row.pinned {
    background-color: color-mix(in srgb, var(--type-accent, var(--blue)) 11%, var(--surface));
  }
  .detail-row {
    background-color: color-mix(in srgb, var(--type-accent, var(--blue)) 5%, var(--surface));
  }
  .detail-row td:first-child {
    box-shadow: inset 3px 0 0 color-mix(in srgb, var(--type-accent, var(--blue)) 62%, transparent);
  }
  .summary-row.open td {
    border-bottom-color: transparent;
  }
  .items-table tbody tr:last-child td {
    border-bottom: none;
  }
  .cell-name {
    display: flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
    overflow: hidden;
  }
  .cell-truncate {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    min-width: 0;
  }
  .chev {
    width: 14px;
    height: 14px;
    color: var(--muted);
    flex-shrink: 0;
    transition: transform 0.15s ease;
  }
  .chev.open {
    transform: rotate(90deg);
  }
  .table-tags {
    display: flex;
    align-items: center;
    gap: 4px;
    overflow: hidden;
    flex-wrap: nowrap;
  }
  .table-tag {
    max-width: 78px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    display: inline-block;
    line-height: 18px;
    min-height: 22px;
    padding: 1px 7px;
  }
  .tag-more {
    font-size: 11px;
    color: var(--muted);
    flex-shrink: 0;
  }
  .cell-info {
    display: flex;
    align-items: center;
    overflow: hidden;
  }
  .table-actions {
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: 4px;
    flex-wrap: nowrap;
  }
  .table-actions :global(.icon-btn) {
    min-width: 30px;
    min-height: 30px;
    width: 30px;
    height: 30px;
    padding: 5px;
    flex-shrink: 0;
  }
  .table-actions :global(.icon-btn svg) {
    width: 14px;
    height: 14px;
  }
  .detail-td {
    padding: 0 14px 14px;
    border-bottom: 1px solid var(--border);
    white-space: normal;
    overflow: hidden;
  }
  .table-detail-body {
    padding-top: 8px;
    border-top: 1px dashed var(--border);
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: 0;
    overflow: hidden;
  }

  @media (min-width: 640px) {
    .item-card {
      padding: 16px;
    }
  }
</style>
