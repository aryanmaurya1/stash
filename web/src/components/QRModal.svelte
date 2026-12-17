<script lang="ts">
  import { untrack } from 'svelte';
  import {
    apiUrl,
    createShareLink,
    itemQrUrl,
    UnauthorizedError,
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

  let qrSrc = $state(untrack(() => (item.qrFits ? itemQrUrl(item.id) : '')));
  let shareUrl = $state('');
  let generating = $state(false);
  let error = $state('');
  let copied = $state(false);

  function itemLabel(it: VaultItem): string {
    return it.title || it.filename || `Item #${it.id}`;
  }

  async function handleGenerateShareQR() {
    generating = true;
    error = '';
    try {
      const res = await createShareLink(item.id, '1h', 1);
      shareUrl = res.url;
      qrSrc = apiUrl(res.qr_url);
      onNotify('Generated 1-hour one-time QR');
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      error = err instanceof Error ? err.message : String(err);
    } finally {
      generating = false;
    }
  }

  async function handleCopy() {
    if (!shareUrl) return;
    const ok = await copyToClipboard(shareUrl);
    if (ok) {
      copied = true;
      onNotify('Copied share URL');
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
  <div class="modal" role="dialog" aria-modal="true" aria-labelledby="qr-modal-title">
    <div class="modal-head">
      <div>
        <h2 id="qr-modal-title">QR Code · {itemLabel(item)}</h2>
        <p class="modal-sub">
          {#if shareUrl}
            One-time Share Link QR (expires in 1h)
          {:else if item.qrFits}
            Direct text QR payload (scan with phone camera)
          {:else}
            Scoped Share Link QR required
          {/if}
        </p>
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

    {#if qrSrc}
      <div class="qr-box">
        <img src={qrSrc} alt="QR Code" />
      </div>
    {:else}
      <div class="empty-qr">
        {#if item.type === 'file' || item.type === 'bundle'}
          Files and bundles transfer via a scoped Share Link QR.
        {:else if item.burnAfterRead}
          Burn-on-read items transfer via a one-time Share Link QR.
        {:else}
          Item exceeds direct QR capacity (858 bytes). Generate a one-time Share Link QR below.
        {/if}
      </div>
    {/if}

    {#if shareUrl}
      <p class="note mono">{shareUrl}</p>
    {:else if item.qrFits && item.type === 'secret'}
      <p class="note warn">Encodes raw secret text. Prefer a one-time Share Link QR when scanning in public.</p>
    {/if}

    <div class="modal-actions">
      {#if !shareUrl}
        <button
          type="button"
          class={qrSrc ? '' : 'btn-primary'}
          disabled={generating}
          onclick={handleGenerateShareQR}
        >
          {generating
            ? 'Generating...'
            : qrSrc
              ? 'Switch to One-Time Share QR'
              : 'Generate 1-Hour One-Time QR'}
        </button>
      {:else}
        <button type="button" class="btn-primary" onclick={handleCopy}>
          {copied ? 'Copied!' : 'Copy Share URL'}
        </button>
      {/if}
    </div>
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
  .qr-box {
    background: #fff;
    padding: 14px;
    border-radius: 8px;
    width: fit-content;
    margin: 0 auto;
  }
  .qr-box img {
    width: 210px;
    height: 210px;
    display: block;
  }
  .empty-qr {
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 20px 14px;
    text-align: center;
    color: var(--muted);
    font-size: 13px;
  }
  .note {
    margin: 0;
    font-size: 12px;
    color: var(--muted);
    text-align: center;
    word-break: break-all;
  }
  .note.warn {
    color: var(--amber);
  }
</style>
