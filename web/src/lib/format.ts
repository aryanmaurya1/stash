export function formatSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 1024) {
    return `${Math.max(0, Math.floor(bytes || 0))} B`;
  }
  if (bytes < 1024 * 1024) {
    return `${(bytes / 1024).toFixed(1)} KB`;
  }
  if (bytes < 1024 * 1024 * 1024) {
    return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
  }
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`;
}

export function formatAgo(iso: string): string {
  if (!iso) return '';
  const ts = new Date(iso).getTime();
  if (Number.isNaN(ts)) return '';
  const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000));
  if (diffSec < 60) return 'just now';
  const min = Math.floor(diffSec / 60);
  if (min < 60) return `${min}m ago`;
  const hr = Math.floor(min / 60);
  if (hr < 24) return `${hr}h ago`;
  const days = Math.floor(hr / 24);
  if (days < 30) return `${days}d ago`;
  return new Date(ts).toLocaleDateString(undefined, {
    day: 'numeric',
    month: 'short',
    year: 'numeric',
  });
}

export function formatTTLLeft(iso?: string): string {
  if (!iso) return '';
  const ts = new Date(iso).getTime();
  if (Number.isNaN(ts)) return '';
  const diffSec = Math.floor((ts - Date.now()) / 1000);
  if (diffSec <= 0) return 'expired';
  if (diffSec < 60) return `${Math.max(1, diffSec)}s left`;
  const min = Math.floor(diffSec / 60);
  if (min < 60) return `${min}m left`;
  const hr = Math.floor(min / 60);
  if (hr < 48) return `${hr}h left`;
  return `${Math.floor(hr / 24)}d left`;
}

export function isTTLUrgent(iso?: string): boolean {
  if (!iso) return false;
  const ts = new Date(iso).getTime();
  if (Number.isNaN(ts)) return false;
  return ts - Date.now() <= 3600 * 1000;
}

export async function copyToClipboard(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    // fallback below
  }
  const ta = document.createElement('textarea');
  try {
    ta.value = text;
    ta.setAttribute('readonly', 'true');
    ta.className = 'sr-copy-fallback';
    document.body.appendChild(ta);
    ta.select();
    return document.execCommand('copy'); // false means refused, it does not throw
  } catch {
    return false;
  } finally {
    document.body.removeChild(ta);
  }
}

export function handleTabKey(e: KeyboardEvent, updateValue: (val: string) => void): void {
  if (e.key !== 'Tab' || e.ctrlKey || e.metaKey || e.altKey) return;
  const ta = e.currentTarget as HTMLTextAreaElement | null;
  if (!ta) return;
  e.preventDefault();
  const start = ta.selectionStart;
  const end = ta.selectionEnd;
  const val = ta.value;

  if (start === end && !e.shiftKey) {
    const next = val.slice(0, start) + '  ' + val.slice(end);
    ta.value = next;
    ta.selectionStart = ta.selectionEnd = start + 2;
    updateValue(next);
    return;
  }

  const lineStart = val.lastIndexOf('\n', start - 1) + 1;
  const block = val.slice(lineStart, end);
  const lines = block.split('\n');
  const edited = e.shiftKey
    ? lines
        .map((l) => (l.startsWith('  ') ? l.slice(2) : l.startsWith('\t') ? l.slice(1) : l))
        .join('\n')
    : lines.map((l) => '  ' + l).join('\n');
  const next = val.slice(0, lineStart) + edited + val.slice(end);
  ta.value = next;
  ta.selectionStart = lineStart;
  ta.selectionEnd = lineStart + edited.length;
  updateValue(next);
}

export function getPublicShareToken(): string | null {
  const m = window.location.pathname.match(/\/s\/([^/]+)\/?$/);
  return m ? decodeURIComponent(m[1]) : null;
}
