<script lang="ts">
  import {
    apiUrl,
    createShareLink,
    UnauthorizedError,
    type ShareCreateResponse,
    type VaultItem,
  } from '../lib/api';
  import { copyToClipboard } from '../lib/format';

  interface Props {
    item: VaultItem;
    onClose: () => void;
    onUnauthorized: () => void;
    onNotify: (msg: string) => void;
  }

  let { item, onClose, onUnauthorized, onNotify }: Props = $props();

  let ttl = $state('24h');
  let maxViews = $state(1);
  let creating = $state(false);
  let error = $state('');
  let result = $state<ShareCreateResponse | null>(null);
  let copied = $state(false);

  function itemLabel(it: VaultItem): string {
    return it.title || it.filename || `Item #${it.id}`;
  }

  async function handleGenerate(e: SubmitEvent) {
    e.preventDefault();
    creating = true;
    error = '';
    try {
      const res = await createShareLink(item.id, ttl, maxViews);
      result = res;
      const ok = await copyToClipboard(res.url);
      if (ok) {
        copied = true;
        onNotify('Share link generated & copied');
        setTimeout(() => {
          copied = false;
        }, 1500);
      } else {
        onNotify('Share link generated');
      }
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      error = err instanceof Error ? err.message : String(err);
    } finally {
      creating = false;
    }
  }

  async function handleCopy() {
    if (!result) return;
    const ok = await copyToClipboard(result.url);
    if (ok) {
      copied = true;
      onNotify('Copied share link');
      setTimeout(() => {
        copied = false;
      }, 1500);
    }
  }
</script>

<div
  class="modal-backdrop"
  role="presentation"
  onclick={(e) => {
    if (e.target === e.currentTarget) onClose();
  }}
>
  <div class="modal" role="dialog" aria-modal="true" aria-labelledby="share-modal-title">
    <div class="modal-head">
      <div>
        <h2 id="share-modal-title">Share Encrypted Item</h2>
        <p class="modal-sub">Sharing: {itemLabel(item)}</p>
      </div>
      <button type="button" class="icon-btn" onclick={onClose} aria-label="Close modal" title="Close">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
          <line x1="18" y1="6" x2="6" y2="18" />
          <line x1="6" y1="6" x2="18" y2="18" />
        </svg>
      </button>
    </div>

    {#if error}
      <div class="err-box">{error}</div>
    {/if}

    <form class="share-form" onsubmit={handleGenerate}>
      <div class="fields-grid">
        <label>
          <span>Expires after</span>
          <select bind:value={ttl}>
            <option value="15m">15 minutes</option>
            <option value="1h">1 hour</option>
            <option value="24h">24 hours</option>
            <option value="7d">7 days</option>
          </select>
        </label>
        <label>
          <span>Max views / downloads</span>
          <select bind:value={maxViews}>
            <option value={1}>1 (One-time link)</option>
            <option value={5}>5 views</option>
            <option value={25}>25 views</option>
            <option value={0}>Unlimited until expiry</option>
          </select>
        </label>
      </div>
      <button type="submit" class="btn-primary full-btn" disabled={creating}>
        {creating ? 'Generating...' : 'Generate Share Link'}
      </button>
    </form>

    {#if result}
      <div class="result-box">
        <div class="url-row">
          <input type="text" class="mono" readonly value={result.url} aria-label="Share URL" />
          <button type="button" class="btn-primary" onclick={handleCopy}>
            {copied ? 'Copied!' : 'Copy'}
          </button>
        </div>
        <div class="qr-wrap">
          <img src={apiUrl(result.qr_url)} alt="Share link QR code" />
        </div>
        <p class="hint">Preview bots will not consume views — recipient must tap Reveal or Download.</p>
      </div>
    {/if}
  </div>
</div>

<style>
  .err-box {
    color: var(--red);
    background: rgba(239, 68, 68, 0.12);
    border: 1px solid rgba(239, 68, 68, 0.3);
    border-radius: 6px;
    padding: 8px 10px;
    font-size: 12px;
  }
  .share-form {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .fields-grid {
    display: grid;
    grid-template-columns: 1fr;
    gap: 10px;
  }
  label {
    display: flex;
    flex-direction: column;
    gap: 5px;
    font-size: 12px;
    color: var(--muted);
  }
  .full-btn {
    width: 100%;
  }
  .result-box {
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 12px;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }
  .url-row {
    display: flex;
    gap: 8px;
  }
  .url-row input {
    flex: 1;
    min-width: 0;
  }
  .qr-wrap {
    display: flex;
    justify-content: center;
    padding: 10px;
    background: #fff;
    border-radius: 6px;
    width: fit-content;
    margin: 0 auto;
  }
  .qr-wrap img {
    width: 150px;
    height: 150px;
    display: block;
  }
  .hint {
    margin: 0;
    font-size: 12px;
    color: var(--muted);
    text-align: center;
  }
  @media (min-width: 500px) {
    .fields-grid {
      grid-template-columns: 1fr 1fr;
    }
  }
</style>
