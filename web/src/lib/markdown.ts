import { copyToClipboard } from './format';

export interface MarkdownActionParams {
  html: string;
  interactiveTasks?: boolean;
  onToggleTask?: (index: number, checked: boolean, revert: () => void) => void;
  onCopyCode?: () => void;
  /** The text is cut short, so its last code block may be too: offer no copy buttons. */
  partial?: boolean;
}

export function enhanceMarkdown(node: HTMLElement, initial: MarkdownActionParams) {
  let params = initial;

  function apply() {
    // Wrap <pre> blocks with a copy button
    const pres = params.partial ? [] : Array.from(node.querySelectorAll('pre'));
    for (const pre of pres) {
      if (pre.parentElement?.classList.contains('md-pre-wrap')) continue;
      const wrap = document.createElement('div');
      wrap.className = 'md-pre-wrap';
      pre.replaceWith(wrap);

      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'md-copy-btn';
      btn.textContent = 'Copy';
      btn.setAttribute('aria-label', 'Copy code block');
      btn.addEventListener('click', async (ev) => {
        ev.stopPropagation();
        const ok = await copyToClipboard(pre.textContent || '');
        if (ok) {
          btn.textContent = 'Copied!';
          params.onCopyCode?.();
          setTimeout(() => {
            btn.textContent = 'Copy';
          }, 1500);
        }
      });

      wrap.append(pre, btn);
    }

    // Enable GFM task checkboxes if interactive
    const boxes = Array.from(node.querySelectorAll<HTMLInputElement>('input[type="checkbox"]'));
    boxes.forEach((chk, idx) => {
      if (!params.interactiveTasks || !params.onToggleTask) {
        chk.disabled = true;
        return;
      }
      chk.disabled = false;
      chk.onchange = (ev) => {
        ev.stopPropagation();
        const nextChecked = chk.checked;
        chk.disabled = true;
        params.onToggleTask?.(idx, nextChecked, () => {
          chk.checked = !nextChecked;
          chk.disabled = false;
        });
      };
    });
  }

  // Run after Svelte renders {@html ...}
  queueMicrotask(apply);

  return {
    update(next: MarkdownActionParams) {
      params = next;
      queueMicrotask(apply);
    },
  };
}
