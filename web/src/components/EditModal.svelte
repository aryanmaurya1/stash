<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import {
    editItem,
    fetchItemBody,
    renderMarkdownPreview,
    UnauthorizedError,
    type VaultItem,
  } from '../lib/api';
  import { handleTabKey } from '../lib/format';
  import { enhanceMarkdown } from '../lib/markdown';

  interface Props {
    item: VaultItem;
    onClose: () => void;
    onSaved: () => void;
    onUnauthorized: () => void;
    /** Keeps the dialog and its contents, but out of sight, while the user signs in again. */
    hidden?: boolean;
  }

  let { item, onClose, onSaved, onUnauthorized, hidden = false }: Props = $props();

  const hasBody = $derived(item.type !== 'file' && item.type !== 'bundle');

  let title = $state(untrack(() => item.title || ''));
  let body = $state(untrack(() => item.body || ''));
  let tags = $state(untrack(() => (item.tags || []).join(', ')));
  let ttl = $state('keep');
  let loadingBody = $state(false);
  let mdMode = $state<'write' | 'preview'>('write');
  let mdHtml = $state('');
  let renderingMd = $state(false);
  let saving = $state(false);
  let error = $state('');

  let confirmingDiscard = $state(false);
  const original = untrack(() => ({ title, tags }));
  let originalBody = untrack(() => body);

  export function isDirty(): boolean {
    return (
      title !== original.title || tags !== original.tags || ttl !== 'keep' || body !== originalBody
    );
  }

  /** Closes the dialog, after asking if that would lose changes. */
  export function requestClose() {
    if (saving) return;
    if (!isDirty()) {
      onClose();
      return;
    }
    confirmingDiscard = !confirmingDiscard;
  }

  onMount(async () => {
    if (hasBody && !item.body) {
      loadingBody = true;
      try {
        body = await fetchItemBody(item.id, false);
        originalBody = body;
      } catch (err) {
        if (err instanceof UnauthorizedError) {
          onUnauthorized();
          return;
        }
        error = err instanceof Error ? err.message : String(err);
      } finally {
        loadingBody = false;
      }
    }
  });

  async function switchMdMode(mode: 'write' | 'preview') {
    mdMode = mode;
    if (mode === 'preview') {
      renderingMd = true;
      try {
        mdHtml = await renderMarkdownPreview(body);
      } catch (err) {
        if (err instanceof UnauthorizedError) {
          onUnauthorized();
          return;
        }
        mdHtml = '';
        error = err instanceof Error ? err.message : String(err);
      } finally {
        renderingMd = false;
      }
    }
  }

  async function handleSubmit(e: SubmitEvent) {
    e.preventDefault();
    if (hasBody && !body.trim()) {
      error = 'Body is required';
      mdMode = 'write';
      return;
    }
    saving = true;
    error = '';
    try {
      await editItem(item.id, {
        title: title.trim(),
        body: hasBody ? body : undefined,
        tags,
        ttl,
      });
      onSaved();
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      error = err instanceof Error ? err.message : String(err);
    } finally {
      saving = false;
    }
  }
</script>

<div
  class="modal-backdrop"
  role="presentation"
  {hidden}
  onclick={(e) => {
    if (e.target === e.currentTarget) requestClose();
  }}
>
  <div class="modal modal-wide" role="dialog" aria-modal="true" aria-labelledby="edit-modal-title">
    <div class="modal-head">
      <div>
        <h2 id="edit-modal-title">Edit {item.type}</h2>
        <p class="modal-sub">{item.filename || item.title || `Item #${item.id}`}</p>
      </div>
      <button type="button" class="icon-btn" onclick={requestClose} aria-label="Close modal" title="Close">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
          <line x1="18" y1="6" x2="6" y2="18" />
          <line x1="6" y1="6" x2="18" y2="18" />
        </svg>
      </button>
    </div>

    {#if error}
      <div class="err-box">{error}</div>
    {/if}

    <form class="edit-form" onsubmit={handleSubmit}>
      <label>
        <span>Title</span>
        <input bind:value={title} type="text" maxlength="200" placeholder="Title (optional)" />
      </label>

      {#if hasBody}
        {#if loadingBody}
          <div class="loading-box">Decrypting body...</div>
        {:else}
          <div class="body-group">
            <div class="body-head">
              <span>Content</span>
              {#if item.type === 'note'}
                <div class="mode-tabs" role="group" aria-label="Markdown mode">
                  <button
                    type="button"
                    class:active={mdMode === 'write'}
                    onclick={() => switchMdMode('write')}
                  >
                    Write
                  </button>
                  <button
                    type="button"
                    class:active={mdMode === 'preview'}
                    onclick={() => switchMdMode('preview')}
                  >
                    Preview
                  </button>
                </div>
              {/if}
            </div>

            {#if item.type === 'note' && mdMode === 'preview'}
              <div class="md-preview md" use:enhanceMarkdown={{ html: mdHtml }}>
                {#if renderingMd}
                  <span class="muted-txt">Rendering preview...</span>
                {:else}
                  {@html mdHtml}
                {/if}
              </div>
            {:else}
              <textarea
                bind:value={body}
                class="mono"
                rows="8"
                required
                onkeydown={(e) => {
                  handleTabKey(e, (v) => (body = v));
                  if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
                    e.preventDefault();
                    (e.currentTarget as HTMLTextAreaElement).form?.requestSubmit();
                  }
                }}
              ></textarea>
            {/if}
          </div>
        {/if}
      {/if}

      <div class="meta-grid">
        <label>
          <span>Tags</span>
          <input bind:value={tags} type="text" maxlength="200" placeholder="ssh, prod, homelab" />
        </label>
        <label>
          <span>Expiration</span>
          <select bind:value={ttl}>
            <option value="keep">Keep current expiry</option>
            <option value="clear">Never expire (clear TTL)</option>
            <option value="15m">Expire in 15 min</option>
            <option value="1h">Expire in 1 hour</option>
            <option value="24h">Expire in 24 hours</option>
            <option value="7d">Expire in 7 days</option>
          </select>
        </label>
      </div>

      {#if confirmingDiscard}
        <div class="modal-actions" role="alert">
          <span class="discard-ask">Discard your changes?</span>
          <button type="button" onclick={() => (confirmingDiscard = false)}>Keep editing</button>
          <button type="button" class="btn-danger" onclick={onClose}>Discard</button>
        </div>
      {:else}
        <div class="modal-actions">
          <button type="button" onclick={requestClose}>Cancel</button>
          <button type="submit" class="btn-primary" disabled={saving || loadingBody}>
            {saving ? 'Saving...' : 'Save changes'}
          </button>
        </div>
      {/if}
    </form>
  </div>
</div>

<style>
  .discard-ask {
    margin-right: auto;
    align-self: center;
    font-size: 13px;
    font-weight: 500;
  }
  .err-box {
    color: var(--red);
    background: rgba(239, 68, 68, 0.12);
    border: 1px solid rgba(239, 68, 68, 0.3);
    border-radius: 6px;
    padding: 8px 10px;
    font-size: 12px;
  }
  .edit-form {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  label,
  .body-group {
    display: flex;
    flex-direction: column;
    gap: 5px;
    font-size: 12px;
    color: var(--muted);
  }
  .body-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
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
    min-height: 26px;
    padding: 3px 9px;
    font-size: 12px;
  }
  .mode-tabs button + button {
    border-left: 1px solid var(--border);
  }
  .mode-tabs button.active {
    background: var(--blue);
    color: #fff;
  }
  .md-preview {
    min-height: 160px;
    max-height: 320px;
    overflow-y: auto;
    padding: 10px 12px;
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
  }
  .loading-box {
    padding: 16px;
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
    color: var(--muted);
    font-size: 13px;
  }
  .muted-txt {
    color: var(--muted);
  }
  .meta-grid {
    display: grid;
    grid-template-columns: 1fr;
    gap: 10px;
  }
  @media (min-width: 520px) {
    .meta-grid {
      grid-template-columns: 1fr 1fr;
    }
  }
</style>
