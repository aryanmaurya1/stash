<script lang="ts">
  import { onMount } from 'svelte';
  import {
    fetchVaultStatus,
    revokeOtherSessions,
    revokeSession,
    revokeShare,
    UnauthorizedError,
    vaultBackupUrl,
    type VaultStatusResponse,
  } from '../lib/api';
  import { formatSize } from '../lib/format';

  interface Props {
    onClose: () => void;
    onUnauthorized: () => void;
    onNotify: (msg: string) => void;
  }

  let { onClose, onUnauthorized, onNotify }: Props = $props();

  let loading = $state(true);
  let error = $state('');
  let data = $state<VaultStatusResponse | null>(null);
  let busyKey = $state('');

  async function load() {
    loading = true;
    error = '';
    try {
      data = await fetchVaultStatus();
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      error = err instanceof Error ? err.message : String(err);
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    load();
  });

  async function handleRevokeOthers() {
    busyKey = 'others';
    try {
      await revokeOtherSessions();
      onNotify('Revoked other sessions');
      await load();
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      error = err instanceof Error ? err.message : String(err);
    } finally {
      busyKey = '';
    }
  }

  async function handleRevokeSession(id: string) {
    busyKey = `sess:${id}`;
    try {
      await revokeSession(id);
      onNotify('Session revoked');
      await load();
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      error = err instanceof Error ? err.message : String(err);
    } finally {
      busyKey = '';
    }
  }

  async function handleRevokeShare(id: number) {
    busyKey = `share:${id}`;
    try {
      await revokeShare(id);
      onNotify('Share link revoked');
      await load();
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        onUnauthorized();
        return;
      }
      error = err instanceof Error ? err.message : String(err);
    } finally {
      busyKey = '';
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
  <div class="modal modal-wide" role="dialog" aria-modal="true" aria-labelledby="vault-modal-title">
    <div class="modal-head">
      <div>
        <h2 id="vault-modal-title">Vault Status & Security</h2>
        <p class="modal-sub">Encrypted storage, active sessions, share links & backup</p>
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

    {#if loading && !data}
      <p class="muted-msg">Loading vault status...</p>
    {:else if data}
      {@const st = data.stats}
      <div class="stats-grid">
        <div class="stat-card">
          <span class="stat-label">Vault Items</span>
          <strong class="stat-val">{st.all}</strong>
          <span class="stat-sub mono">{st.snippets} snip · {st.notes} note · {st.files} file · {st.secrets} sec</span>
        </div>
        <div class="stat-card">
          <span class="stat-label">Encrypted Disk</span>
          <strong class="stat-val">{formatSize(st.db_bytes + st.blob_bytes)}</strong>
          <span class="stat-sub mono">DB {formatSize(st.db_bytes)} · {st.blob_count} blobs</span>
        </div>
        <div class="stat-card">
          <span class="stat-label">Upload Limit</span>
          <strong class="stat-val">{data.max_upload_mb} MB</strong>
          <span class="stat-sub mono">{st.active_sessions} sess · {st.active_shares} shares</span>
        </div>
      </div>

      <div class="sec-box">
        <div class="sec-row">
          <div>
            <strong class="sec-title">Encrypted Backup (.zip)</strong>
            <p class="sec-desc">Atomic SQLite snapshot + encrypted blobs (requires STASH_SECRET)</p>
          </div>
          <a class="btn-link btn-primary" href={vaultBackupUrl()}>Download</a>
        </div>
      </div>

      <div class="sec-box">
        <div class="sec-head">
          <h3>Active Sessions ({data.sessions?.length || 0})</h3>
          {#if (data.sessions?.length || 0) > 1}
            <button
              type="button"
              class="btn-danger-outline"
              disabled={busyKey === 'others'}
              onclick={handleRevokeOthers}
            >
              Revoke others
            </button>
          {/if}
        </div>
        <ul class="item-list">
          {#each data.sessions || [] as sess (sess.id)}
            <li class="sec-row">
              <div class="row-info">
                <strong class="row-name">{sess.label || `${sess.user} (${sess.id})`}</strong>
                <span class="sec-desc mono">
                  {sess.current ? 'Current device · ' : ''}Expires {new Date(sess.expires_at * 1000).toLocaleDateString()}
                </span>
              </div>
              {#if sess.current}
                <span class="badge ok">Current</span>
              {:else}
                <button
                  type="button"
                  class="btn-danger-outline"
                  disabled={busyKey === `sess:${sess.id}`}
                  onclick={() => handleRevokeSession(sess.id)}
                >
                  Revoke
                </button>
              {/if}
            </li>
          {/each}
        </ul>
      </div>

      <div class="sec-box">
        <div class="sec-head">
          <h3>Active Share Links ({data.shares?.length || 0})</h3>
        </div>
        {#if !data.shares?.length}
          <p class="sec-desc">No active public share links.</p>
        {:else}
          <ul class="item-list">
            {#each data.shares as sh (sh.id)}
              <li class="sec-row">
                <div class="row-info">
                  <div class="share-head-line">
                    <span class={`badge ${sh.item_type}`}>{sh.item_type}</span>
                    <strong class="row-name">{sh.item_title}</strong>
                  </div>
                  <span class="sec-desc mono">
                    {sh.max_views > 0 ? `${sh.views}/${sh.max_views} views` : `${sh.views} views`} · Expires {new Date(sh.expires_at).toLocaleString()}
                  </span>
                </div>
                <button
                  type="button"
                  class="btn-danger-outline"
                  disabled={busyKey === `share:${sh.id}`}
                  onclick={() => handleRevokeShare(sh.id)}
                >
                  Revoke
                </button>
              </li>
            {/each}
          </ul>
        {/if}
      </div>
    {/if}
  </div>
</div>

<style>
  .muted-msg {
    color: var(--muted);
    margin: 8px 0;
  }
  .err-box {
    color: var(--red);
    background: rgba(239, 68, 68, 0.12);
    border: 1px solid rgba(239, 68, 68, 0.3);
    border-radius: 6px;
    padding: 8px 10px;
    font-size: 12px;
  }
  .stats-grid {
    display: grid;
    grid-template-columns: 1fr;
    gap: 8px;
  }
  .stat-card {
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 10px 12px;
    display: flex;
    flex-direction: column;
    gap: 3px;
  }
  .stat-label {
    font-size: 11px;
    color: var(--muted);
    text-transform: uppercase;
    letter-spacing: 0.4px;
  }
  .stat-val {
    font-size: 16px;
    font-weight: 600;
  }
  .stat-sub {
    color: var(--muted);
    font-size: 11px;
  }
  .sec-box {
    background: var(--bg);
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 12px;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }
  .sec-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }
  .sec-head h3 {
    margin: 0;
    font-size: 13px;
    font-weight: 600;
  }
  .sec-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
  }
  .sec-title {
    font-size: 13px;
  }
  .sec-desc {
    margin: 2px 0 0;
    font-size: 12px;
    color: var(--muted);
  }
  .item-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .item-list li {
    padding-top: 8px;
    border-top: 1px solid var(--border);
  }
  .item-list li:first-child {
    padding-top: 0;
    border-top: none;
  }
  .row-info {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }
  .row-name {
    font-size: 13px;
    word-break: break-word;
  }
  .share-head-line {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }
  @media (min-width: 560px) {
    .stats-grid {
      grid-template-columns: repeat(3, 1fr);
    }
  }
</style>
