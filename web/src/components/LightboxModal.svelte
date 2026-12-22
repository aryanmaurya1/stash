<script lang="ts">
  import { untrack } from 'svelte';

  export interface LightboxImage {
    previewUrl: string;
    downloadUrl: string;
    title: string;
    sizeLabel: string;
  }

  interface Props {
    images: LightboxImage[];
    initialIndex: number;
    onClose: () => void;
  }

  let { images, initialIndex, onClose }: Props = $props();

  let index = $state(untrack(() => initialIndex));
  let zoomed = $state(false);

  const current = $derived(images[index] || images[0]);

  function prev() {
    if (images.length <= 1) return;
    zoomed = false;
    index = (index - 1 + images.length) % images.length;
  }

  function next() {
    if (images.length <= 1) return;
    zoomed = false;
    index = (index + 1) % images.length;
  }
</script>

<svelte:window
  onkeydown={(e) => {
    if (e.key === 'ArrowLeft') {
      e.preventDefault();
      prev();
    } else if (e.key === 'ArrowRight') {
      e.preventDefault();
      next();
    }
  }}
/>

{#if current}
  <div
    class="lb-backdrop"
    role="dialog"
    aria-modal="true"
    aria-label="Image preview"
    tabindex="-1"
    onclick={(e) => {
      if (e.target === e.currentTarget) onClose();
    }}
    onkeydown={(e) => {
      if (e.key === 'Escape') onClose();
    }}
  >
    <div class="lb-bar">
      <div class="lb-title">
        <strong>{current.title}</strong>
        {#if current.sizeLabel}
          <span class="mono lb-size">{current.sizeLabel}</span>
        {/if}
        {#if images.length > 1}
          <span class="mono lb-size">({index + 1}/{images.length})</span>
        {/if}
      </div>
      <div class="lb-actions">
        <button type="button" onclick={() => (zoomed = !zoomed)} title="Toggle zoom">
          {zoomed ? 'Fit' : '1:1'}
        </button>
        <a class="btn-link" href={current.downloadUrl}>Download</a>
        <button type="button" class="icon-btn" onclick={onClose} aria-label="Close preview" title="Close">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <line x1="18" y1="6" x2="6" y2="18" />
            <line x1="6" y1="6" x2="18" y2="18" />
          </svg>
        </button>
      </div>
    </div>

    <div
      class="lb-stage"
      class:zoomed
      role="presentation"
      onclick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      {#if images.length > 1}
        <button type="button" class="nav-btn prev" onclick={prev} aria-label="Previous image" title="Previous">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round">
            <polyline points="15 18 9 12 15 6" />
          </svg>
        </button>
      {/if}

      <button
        type="button"
        class="img-btn"
        onclick={() => (zoomed = !zoomed)}
        aria-label={zoomed ? 'Zoom to fit' : 'Zoom 1:1'}
      >
        <img src={current.previewUrl} alt={current.title} />
      </button>

      {#if images.length > 1}
        <button type="button" class="nav-btn next" onclick={next} aria-label="Next image" title="Next">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round">
            <polyline points="9 18 15 12 9 6" />
          </svg>
        </button>
      {/if}
    </div>
  </div>
{/if}

<style>
  .lb-backdrop {
    position: fixed;
    inset: 0;
    background: rgba(10, 12, 16, 0.92);
    z-index: 70;
    display: flex;
    flex-direction: column;
    overscroll-behavior: contain;
  }
  .lb-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 10px 14px;
    background: var(--surface);
    border-bottom: 1px solid var(--border);
    flex-wrap: wrap;
  }
  .lb-title {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
    flex-wrap: wrap;
    font-size: 13px;
  }
  .lb-title strong {
    word-break: break-all;
  }
  .lb-size {
    color: var(--muted);
  }
  .lb-actions {
    display: flex;
    align-items: center;
    gap: 6px;
  }
  .lb-stage {
    flex: 1;
    position: relative;
    display: flex;
    align-items: center;
    justify-content: center;
    overflow: auto;
    overscroll-behavior: contain;
    padding: 12px;
  }
  .lb-stage.zoomed {
    align-items: flex-start;
    justify-content: flex-start;
  }
  .img-btn {
    background: transparent;
    border: none;
    padding: 0;
    cursor: zoom-in;
    max-width: 100%;
    max-height: 100%;
  }
  .lb-stage.zoomed .img-btn {
    cursor: zoom-out;
    max-width: none;
    max-height: none;
  }
  .img-btn img {
    max-width: 100%;
    max-height: calc(100dvh - 84px);
    object-fit: contain;
    border-radius: 4px;
    display: block;
  }
  .lb-stage.zoomed .img-btn img {
    max-width: none;
    max-height: none;
  }
  .nav-btn {
    position: fixed;
    top: 50%;
    transform: translateY(-50%);
    width: 38px;
    height: 38px;
    border-radius: 999px;
    padding: 0;
    z-index: 2;
  }
  .nav-btn svg {
    width: 18px;
    height: 18px;
  }
  .nav-btn.prev {
    left: 12px;
  }
  .nav-btn.next {
    right: 12px;
  }
</style>
