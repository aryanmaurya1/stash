import { getPublicShareToken } from './format';

export type ItemType = 'snippet' | 'note' | 'secret' | 'file' | 'bundle';
export type MediaKind = '' | 'image' | 'video' | 'audio' | 'pdf' | 'text';
export type SortMode = 'newest' | 'updated' | 'oldest' | 'largest' | 'title';

export interface BundleFile {
  id: number;
  ord: number;
  filename: string;
  size: number;
  mediaKind: MediaKind;
  isZip: boolean;
}

export interface VaultItem {
  id: number;
  type: ItemType;
  title: string;
  filename: string;
  size: number;
  body?: string;
  html?: string;
  /** The start of a long text. The list then has no body, and html covers only this part. */
  preview?: string;
  mediaKind: MediaKind;
  isZip: boolean;
  files?: BundleFile[];
  createdAt: string;
  updatedAt: string;
  expiresAt?: string;
  burnAfterRead: boolean;
  tags: string[];
  pinned: boolean;
  qrFits: boolean;
  /** The text cannot be decrypted; the item can only be deleted. */
  damaged?: boolean;
}

export interface TypeCounts {
  all: number;
  snippets: number;
  notes: number;
  images: number;
  documents: number;
  media: number;
  archives: number;
  files: number;
  secrets: number;
}

export interface TagCount {
  name: string;
  count: number;
}

export interface ItemsListResponse {
  items: VaultItem[];
  counts: TypeCounts;
  tags: TagCount[];
  page: number;
  hasMore: boolean;
}

export interface AuthSession {
  authenticated: boolean;
  username: string;
  maxUploadBytes: number;
  maxUploadMB: number;
}

export interface ZipEntry {
  name: string;
  size: number;
  compressed: number;
  is_dir: boolean;
  mod_time: string;
}

export interface ZipListResponse {
  entries: ZipEntry[];
  truncated: boolean;
}

export interface ShareCreateResponse {
  id: number;
  token: string;
  url: string;
  qr_url: string;
  expires_at: number;
  ttl_left: string;
  max_views: number;
}

export interface SessionInfo {
  id: string;
  user: string;
  label: string;
  created_at: number;
  expires_at: number;
  current: boolean;
}

export interface ActiveShare {
  id: number;
  item_id: number;
  item_title: string;
  item_type: ItemType;
  expires_at: string;
  max_views: number;
  views: number;
  created_at: string;
}

export interface VaultStats {
  all: number;
  snippets: number;
  notes: number;
  files: number;
  secrets: number;
  db_bytes: number;
  blob_bytes: number;
  blob_count: number;
  active_sessions: number;
  active_shares: number;
}

export interface VaultStatusResponse {
  stats: VaultStats;
  sessions: SessionInfo[];
  shares: ActiveShare[];
  max_upload_mb: number;
  base_url: string;
}

export interface PublicShareInspect {
  expired: boolean;
  token: string;
  type: ItemType;
  title: string;
  filename: string;
  size: number;
  files?: BundleFile[];
  burnAfterRead: boolean;
  expiresAt: string;
  ttlLeft: string;
  maxViews: number;
  views: number;
  remaining: number;
}

export interface PublicShareConsumed {
  type: ItemType;
  title: string;
  body: string;
  html?: string;
  /** 0 means unlimited. */
  maxViews: number;
  remaining: number;
  burned: boolean;
}

export class UnauthorizedError extends Error {
  constructor(message = 'unauthorized') {
    super(message);
    this.name = 'UnauthorizedError';
  }
}

export function apiUrl(relPath: string): string {
  const clean = relPath.replace(/^\/+/, '');
  if (getPublicShareToken()) {
    const trailing = window.location.pathname.endsWith('/');
    return (trailing ? '../../' : '../') + clean;
  }
  return clean;
}

const XHR_HEADERS: Record<string, string> = {
  'X-Requested-With': 'stash',
};

async function parseJSON<T>(res: Response): Promise<T & { error?: string }> {
  const text = await res.text();
  let data: T & { error?: string };
  try {
    data = text ? JSON.parse(text) : ({} as T);
  } catch {
    if (res.status === 401) {
      throw new UnauthorizedError('unauthorized');
    }
    throw new Error(text.trim() || `HTTP ${res.status}`);
  }

  if (res.status === 401) {
    throw new UnauthorizedError(data.error || 'unauthorized');
  }
  if (!res.ok) {
    throw new Error(data.error || `HTTP ${res.status}`);
  }
  return data;
}

async function ensureOk(res: Response): Promise<void> {
  if (res.status === 401) {
    throw new UnauthorizedError('unauthorized');
  }
  if (!res.ok) {
    const text = (await res.text()).trim();
    try {
      const parsed = JSON.parse(text);
      if (parsed?.error) throw new Error(parsed.error);
    } catch (e) {
      if (e instanceof Error && e.message !== text && !e.message.startsWith('Unexpected')) {
        throw e;
      }
    }
    throw new Error(text || `HTTP ${res.status}`);
  }
}

export async function checkSession(): Promise<AuthSession | null> {
  const res = await fetch(apiUrl('api/auth/me'), { headers: XHR_HEADERS });
  if (res.status === 401) return null;
  return parseJSON<AuthSession>(res);
}

export async function login(username: string, password: string): Promise<AuthSession> {
  const res = await fetch(apiUrl('api/auth/login'), {
    method: 'POST',
    headers: { ...XHR_HEADERS, 'Content-Type': 'application/json' },
    body: JSON.stringify({ username, password }),
  });
  return parseJSON<AuthSession>(res);
}

/** Ends the session, or throws if the server did not confirm it. */
export async function logout(): Promise<void> {
  const res = await fetch(apiUrl('api/auth/logout'), {
    method: 'POST',
    headers: XHR_HEADERS,
  });
  if (res.status !== 401) await ensureOk(res);
}

export interface ItemsQuery {
  type?: string;
  q?: string;
  tag?: string;
  sort?: SortMode;
  page?: number;
}

export async function fetchItems(params: ItemsQuery = {}): Promise<ItemsListResponse> {
  const sp = new URLSearchParams();
  if (params.type) sp.set('type', params.type);
  if (params.q?.trim()) sp.set('q', params.q.trim());
  if (params.tag) sp.set('tag', params.tag);
  if (params.sort && params.sort !== 'newest') sp.set('sort', params.sort);
  if (params.page && params.page > 1) sp.set('page', String(params.page));
  const qs = sp.toString();
  const res = await fetch(apiUrl(`api/items${qs ? `?${qs}` : ''}`), {
    headers: XHR_HEADERS,
  });
  return parseJSON<ItemsListResponse>(res);
}

export interface UploadHandle {
  promise: Promise<{ id?: number }>;
  abort: () => void;
}

export function createItemWithProgress(
  fd: FormData,
  onProgress?: (loaded: number, total: number) => void
): UploadHandle {
  const xhr = new XMLHttpRequest();
  const promise = new Promise<{ id?: number }>((resolve, reject) => {
    xhr.open('POST', apiUrl('api/items'));
    xhr.setRequestHeader('X-Requested-With', 'stash');
    xhr.setRequestHeader('Accept', 'application/json');
    if (onProgress) {
      xhr.upload.onprogress = (e) => {
        if (e.lengthComputable) onProgress(e.loaded, e.total);
      };
    }
    xhr.onload = () => {
      if (xhr.status === 401) {
        reject(new UnauthorizedError('unauthorized'));
        return;
      }
      if (xhr.status >= 200 && xhr.status < 300) {
        try {
          resolve(xhr.responseText ? JSON.parse(xhr.responseText) : {});
        } catch {
          resolve({});
        }
        return;
      }
      let msg = xhr.responseText?.trim() || `HTTP ${xhr.status}`;
      try {
        const parsed = JSON.parse(msg);
        if (parsed?.error) msg = parsed.error;
      } catch {
        // plain text error
      }
      reject(new Error(msg));
    };
    xhr.onerror = () => reject(new Error('Network error while uploading'));
    xhr.onabort = () => reject(new Error('Upload cancelled'));
    xhr.send(fd);
  });

  return {
    promise,
    abort: () => xhr.abort(),
  };
}

/** Fetches one item with its full text, where the list may only have a preview. */
export async function fetchItem(id: number): Promise<VaultItem> {
  return parseJSON<VaultItem>(await fetch(apiUrl(`api/items/${id}`), { headers: XHR_HEADERS }));
}

export async function fetchItemBody(id: number, burn = false): Promise<string> {
  // Burn-after-read items are destroyed by reading them, so the server only accepts POST for those.
  const res = await fetch(apiUrl(`api/items/${id}/body`), {
    method: burn ? 'POST' : 'GET',
    headers: XHR_HEADERS,
  });
  await ensureOk(res);
  return res.text();
}

export async function editItem(
  id: number,
  fields: { title: string; body?: string; tags: string; ttl: string }
): Promise<void> {
  const form = new URLSearchParams();
  form.set('title', fields.title);
  form.set('tags', fields.tags);
  form.set('ttl', fields.ttl);
  if (fields.body !== undefined) {
    form.set('body', fields.body);
  }
  const res = await fetch(apiUrl(`api/items/${id}/edit`), {
    method: 'POST',
    headers: XHR_HEADERS,
    body: form,
  });
  await ensureOk(res);
}

export async function togglePin(id: number): Promise<void> {
  const res = await fetch(apiUrl(`api/items/${id}/pin`), {
    method: 'POST',
    headers: XHR_HEADERS,
  });
  await ensureOk(res);
}

export async function deleteItem(id: number): Promise<void> {
  const res = await fetch(apiUrl(`api/items/${id}/delete`), {
    method: 'POST',
    headers: XHR_HEADERS,
  });
  await ensureOk(res);
}

export async function toggleTask(id: number, index: number): Promise<void> {
  const form = new URLSearchParams({ index: String(index) });
  const res = await fetch(apiUrl(`api/items/${id}/toggle-task`), {
    method: 'POST',
    headers: XHR_HEADERS,
    body: form,
  });
  await ensureOk(res);
}

export async function renderMarkdownPreview(markdown: string): Promise<string> {
  const form = new URLSearchParams({ body: markdown });
  const res = await fetch(apiUrl('api/markdown'), {
    method: 'POST',
    headers: XHR_HEADERS,
    body: form,
  });
  await ensureOk(res);
  return res.text();
}

/** Fetches a text file in full. */
export async function fetchFileText(previewUrl: string): Promise<string> {
  const res = await fetch(previewUrl, { headers: XHR_HEADERS });
  await ensureOk(res);
  return res.text();
}

/** Fetches a text file for display, cut to a length the page can show. Do not copy the result. */
export async function fetchTextPreview(previewUrl: string): Promise<string> {
  const txt = await fetchFileText(previewUrl);
  return txt.length > 65536 ? txt.slice(0, 65536) + '\n… (truncated)' : txt;
}

export async function fetchZipEntries(zipUrl: string): Promise<ZipListResponse> {
  const res = await fetch(zipUrl, { headers: XHR_HEADERS });
  return parseJSON<ZipListResponse>(res);
}

export async function createShareLink(
  id: number,
  ttl: string,
  maxViews: number
): Promise<ShareCreateResponse> {
  const form = new URLSearchParams({
    ttl,
    max_views: String(maxViews),
  });
  const res = await fetch(apiUrl(`api/items/${id}/share`), {
    method: 'POST',
    headers: XHR_HEADERS,
    body: form,
  });
  return parseJSON<ShareCreateResponse>(res);
}

export async function fetchVaultStatus(): Promise<VaultStatusResponse> {
  const res = await fetch(apiUrl('api/vault/status'), { headers: XHR_HEADERS });
  return parseJSON<VaultStatusResponse>(res);
}

export async function revokeOtherSessions(): Promise<void> {
  const res = await fetch(apiUrl('api/vault/sessions/revoke-others'), {
    method: 'POST',
    headers: XHR_HEADERS,
  });
  await ensureOk(res);
}

export async function revokeSession(sessionId: string): Promise<void> {
  const form = new URLSearchParams({ id: sessionId });
  const res = await fetch(apiUrl('api/vault/sessions/revoke'), {
    method: 'POST',
    headers: XHR_HEADERS,
    body: form,
  });
  await ensureOk(res);
}

export async function revokeShare(shareId: number): Promise<void> {
  const res = await fetch(apiUrl(`api/vault/shares/${shareId}/revoke`), {
    method: 'POST',
    headers: XHR_HEADERS,
  });
  await ensureOk(res);
}

export async function inspectPublicShare(token: string): Promise<PublicShareInspect> {
  const res = await fetch(apiUrl(`api/shares/${encodeURIComponent(token)}`), {
    headers: XHR_HEADERS,
  });
  if (res.status === 404) {
    return {
      expired: true,
      token,
      type: 'snippet',
      title: '',
      filename: '',
      size: 0,
      burnAfterRead: false,
      expiresAt: '',
      ttlLeft: '',
      maxViews: 0,
      views: 0,
      remaining: 0,
    };
  }
  return parseJSON<PublicShareInspect>(res);
}

export async function consumePublicShareText(token: string): Promise<PublicShareConsumed> {
  const res = await fetch(apiUrl(`api/shares/${encodeURIComponent(token)}/consume`), {
    method: 'POST',
    headers: XHR_HEADERS,
  });
  return parseJSON<PublicShareConsumed>(res);
}

export function itemDownloadUrl(id: number): string {
  return apiUrl(`api/items/${id}/download`);
}

/** Downloads a burn-after-read file. Submitted as a form POST so the browser streams it straight to disk. */
export function submitBurnDownload(url: string): void {
  const form = document.createElement('form');
  form.method = 'POST';
  form.action = url;
  form.hidden = true;
  document.body.appendChild(form);
  form.submit();
  form.remove();
}

export function itemPreviewUrl(id: number): string {
  return apiUrl(`api/items/${id}/preview`);
}

export function itemThumbUrl(id: number): string {
  return apiUrl(`api/items/${id}/thumb`);
}

export function itemQrUrl(id: number): string {
  return apiUrl(`api/items/${id}/qr?t=${Date.now()}`);
}

export function itemZipUrl(id: number): string {
  return apiUrl(`api/items/${id}/zip`);
}

export function itemZipEntryUrl(id: number, entryName: string): string {
  return apiUrl(`api/items/${id}/zip/entry?name=${encodeURIComponent(entryName)}`);
}

export function bundleFileDownloadUrl(itemId: number, fileId: number): string {
  return apiUrl(`api/items/${itemId}/files/${fileId}/download`);
}

export function bundleFilePreviewUrl(itemId: number, fileId: number): string {
  return apiUrl(`api/items/${itemId}/files/${fileId}/preview`);
}

export function bundleFileThumbUrl(itemId: number, fileId: number): string {
  return apiUrl(`api/items/${itemId}/files/${fileId}/thumb`);
}

export function bundleFileZipUrl(itemId: number, fileId: number): string {
  return apiUrl(`api/items/${itemId}/files/${fileId}/zip`);
}

export function bundleFileZipEntryUrl(itemId: number, fileId: number, entryName: string): string {
  return apiUrl(`api/items/${itemId}/files/${fileId}/zip/entry?name=${encodeURIComponent(entryName)}`);
}

export function vaultBackupUrl(): string {
  return apiUrl('api/vault/backup');
}

export function publicShareDownloadActionUrl(token: string): string {
  return apiUrl(`s/${encodeURIComponent(token)}`);
}
