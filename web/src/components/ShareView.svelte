<script lang="ts">
  import { onMount } from 'svelte';
  import {
    consumePublicShareText,
    inspectPublicShare,
    publicShareDownloadActionUrl,
    type PublicShareConsumed,
    type PublicShareInspect,
  } from '../lib/api';
  import { copyToClipboard, formatSize } from '../lib/format';
  import { enhanceMarkdown } from '../lib/markdown';
  import type { Theme } from '../lib/theme';

  interface Props {
    token: string;
    theme: Theme;
    onToggleTheme: () => void;
  }

  let { token, theme, onToggleTheme }: Props = $props();

  let loading = $state(true);
  let info = $state<PublicShareInspect | null>(null);
  let revealed = $state<PublicShareConsumed | null>(null);
  let consuming = $state(false);
  let error = $state('');
  let copied = $state(false);

  onMount(async () => {
    try {
      info = await inspectPublicShare(token);
    } catch (err) {
      error = err instanceof Error ? err.message : String(err);
    } finally {
      loading = false;
    }
  });

  async function handleReveal() {
    if (consuming) return;
    consuming = true;
    error = '';
    try {
      revealed = await consumePublicShareText(token);
    } catch (err) {
      error = err instanceof Error ? err.message : String(err);
    } finally {
      consuming = false;
    }
  }

  async function handleCopy() {
    if (!revealed) return;
    const ok = await copyToClipboard(revealed.body);
    if (ok) {
      copied = true;
      setTimeout(() => {
        copied = false;
      }, 1500);
    }
  }

  function displayTitle(s: PublicShareInspect): string {
    if (s.type === 'file') {
      return s.title ? `${s.title} · ${s.filename}` : s.filename;
    }
    if (s.type === 'bundle') {
      const count = s.files?.length ? `${s.files.length} files` : 'Bundle';
      return s.title ? `${s.title} · ${count}` : count;
    }
    return s.title || `Shared ${s.type}`;
  }
</script>

<header class="share-header">
  <div class="brand">
    <svg class="brand-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <rect x="3" y="11" width="18" height="11" rx="2" />
      <path d="M7 11V7a5 5 0 0 1 10 0v4" />
    </svg>
    <h1>stash</h1>
    <span class="badge ok">AES-256-GCM</span>
  </div>
  <button
    type="button"
    class="icon-btn"
    onclick={onToggleTheme}
    aria-label={theme === 'light' ? 'Switch to dark theme' : 'Switch to light theme'}
    title={theme === 'light' ? 'Switch to dark theme' : 'Switch to light theme'}
  >
    {#if theme === 'light'}
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
        <path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z" />
      </svg>
    {:else}
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
        <circle cx="12" cy="12" r="4" />
        <path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41" />
      </svg>
    {/if}
  </button>
</header>

<main class="share-main">
  <div class="share-card">
    <div class="share-sub">Scoped encrypted share</div>

    {#if loading}
      <p class="muted-text">Checking share link...</p>
    {:else if !info || info.expired}
      <div class="expired-box">
        <strong>Share unavailable</strong>
        <p class="muted-text">
          {error || 'This share link has expired, reached its view limit, or been revoked.'}
        </p>
      </div>
    {:else if revealed}
      <div class="badges-row">
        <span class={`badge ${revealed.type}`}>{revealed.type}</span>
        {#if revealed.burned || (revealed.maxViews > 0 && revealed.remaining === 0)}
          <span class="badge urgent">Link consumed</span>
        {/if}
      </div>
      <h2 class="share-title">{revealed.title || `Shared ${revealed.type}`}</h2>

      {#if revealed.type === 'note' && revealed.html}
        <div
          class="note-box md"
          use:enhanceMarkdown={{ html: revealed.html }}
        >
          {@html revealed.html}
        </div>
      {:else}
        <pre class="code-box mono">{revealed.body}</pre>
      {/if}

      <div class="share-actions">
        <button type="button" class="btn-primary" onclick={handleCopy}>
          {copied ? 'Copied!' : 'Copy to clipboard'}
        </button>
      </div>
    {:else}
      <div class="badges-row">
        <span class={`badge ${info.type}`}>{info.type}</span>
        {#if info.burnAfterRead}
          <span class="badge urgent">Burn on read</span>
        {/if}
        {#if info.ttlLeft}
          <span class="badge">{info.ttlLeft}</span>
        {/if}
        {#if info.maxViews > 0}
          <span class="badge warn">{info.remaining} view{info.remaining === 1 ? '' : 's'} left</span>
        {/if}
      </div>

      <h2 class="share-title">
        {displayTitle(info)}
        {#if info.type === 'file' || info.type === 'bundle'}
          <span class="size-tag mono">({formatSize(info.size)})</span>
        {/if}
      </h2>

      {#if info.type === 'bundle' && info.files?.length && !info.burnAfterRead}
        <ul class="bundle-list">
          {#each info.files as f (f.id)}
            <li>
              <span class="fname">{f.filename}</span>
              <span class="mono muted-text">{formatSize(f.size)}</span>
            </li>
          {/each}
        </ul>
      {/if}

      <p class="muted-text">
        Tap below to decrypt and {info.type === 'file' || info.type === 'bundle' ? 'download' : 'reveal'} this item.
        {#if info.remaining === 1 || info.burnAfterRead}
          This link can only be opened once.
        {/if}
      </p>

      {#if error}
        <div class="err-box">{error}</div>
      {/if}

      {#if info.type === 'file' || info.type === 'bundle'}
        <form method="POST" action={publicShareDownloadActionUrl(token)}>
          <button type="submit" class="btn-primary full-btn">
            {info.type === 'bundle'
              ? `Decrypt & Download (.zip) · ${formatSize(info.size)}`
              : `Decrypt & Download · ${formatSize(info.size)}`}
          </button>
        </form>
      {:else}
        <button type="button" class="btn-primary full-btn" disabled={consuming} onclick={handleReveal}>
          {consuming ? 'Decrypting...' : 'Decrypt & Reveal'}
        </button>
      {/if}
    {/if}
  </div>
</main>

<style>
  .share-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 12px 16px;
    background: var(--surface);
    border-bottom: 1px solid var(--border);
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .brand-icon {
    width: 18px;
    height: 18px;
    color: var(--blue);
  }
  .brand h1 {
    margin: 0;
    font-size: 16px;
    font-weight: 600;
  }
  .share-main {
    padding: 20px 14px;
    display: flex;
    justify-content: center;
  }
  .share-card {
    width: 100%;
    max-width: 520px;
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 8px;
    padding: 18px;
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .share-sub {
    font-size: 12px;
    color: var(--muted);
    text-transform: uppercase;
    letter-spacing: 0.4px;
  }
  .badges-row {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    align-items: center;
  }
  .share-title {
    margin: 0;
    font-size: 16px;
    font-weight: 600;
    word-break: break-word;
  }
  .size-tag {
    color: var(--muted);
    font-weight: 400;
  }
  .muted-text {
    margin: 0;
    color: var(--muted);
    font-size: 13px;
  }
  .expired-box {
    padding: 16px;
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .code-box {
    margin: 0;
    padding: 12px;
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
    overflow-x: auto;
    white-space: pre-wrap;
    word-break: break-word;
    max-height: 55dvh;
  }
  .note-box {
    padding: 12px;
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
  }
  .bundle-list {
    list-style: none;
    margin: 0;
    padding: 0;
    border: 1px solid var(--border);
    border-radius: 6px;
    background: var(--bg);
    max-height: 220px;
    overflow-y: auto;
  }
  .bundle-list li {
    display: flex;
    justify-content: space-between;
    gap: 10px;
    padding: 8px 10px;
    border-bottom: 1px solid var(--border);
    font-size: 13px;
  }
  .bundle-list li:last-child {
    border-bottom: none;
  }
  .fname {
    word-break: break-all;
  }
  .err-box {
    color: var(--red);
    background: rgba(239, 68, 68, 0.12);
    border: 1px solid rgba(239, 68, 68, 0.3);
    border-radius: 6px;
    padding: 8px 10px;
    font-size: 12px;
  }
  .full-btn {
    width: 100%;
  }
  .share-actions {
    display: flex;
    justify-content: flex-end;
  }
  @media (min-width: 640px) {
    .share-header {
      padding: 16px 24px;
    }
    .share-main {
      padding: 40px 24px;
    }
    .share-card {
      padding: 24px;
    }
  }
</style>
