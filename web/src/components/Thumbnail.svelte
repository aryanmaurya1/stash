<script lang="ts">
  interface Props {
    src: string;
    alt: string;
    square?: boolean;
  }

  let { src, alt, square = false }: Props = $props();

  // The server refuses formats it cannot decode and images that are too large.
  let failed = $state(false);
</script>

{#if failed}
  <span class="thumb none" class:square>
    <span>Thumbnail can't be generated</span>
    <span class="view">Click to view image</span>
  </span>
{:else}
  <img class="thumb" class:square {src} {alt} loading="lazy" decoding="async" onerror={() => (failed = true)} />
{/if}

<style>
  .thumb {
    display: block;
    width: 100%;
    height: 170px;
    object-fit: cover;
  }
  .square {
    height: auto;
    aspect-ratio: 1;
  }
  .none {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 6px;
    padding: 6px;
    font-size: 11px;
    line-height: 1.3;
    text-align: center;
    white-space: normal;
    color: var(--muted);
  }
  .view {
    color: var(--blue);
  }
</style>
