<script lang="ts">
  import { onMount, tick } from 'svelte';
  import ComposerForm from './components/ComposerForm.svelte';
  import EditModal from './components/EditModal.svelte';
  import ItemCollection, { type BurnConfirmIntent } from './components/ItemCollection.svelte';
  import LightboxModal, { type LightboxImage } from './components/LightboxModal.svelte';
  import QRModal from './components/QRModal.svelte';
  import ShareModal from './components/ShareModal.svelte';
  import ShareView from './components/ShareView.svelte';
  import VaultModal from './components/VaultModal.svelte';
  import {
    checkSession,
    deleteItem,
    fetchItems,
    login,
    logout,
    submitBurnDownload,
    UnauthorizedError,
    type SortMode,
    type TagCount,
    type TypeCounts,
    type VaultItem,
  } from './lib/api';
  import { getPublicShareToken } from './lib/format';
  import { isTextPaste } from './lib/paste';
  import { readSharedText, shareResultMessage } from './lib/shared';
  import { applyTheme, getInitialTheme, type Theme } from './lib/theme';

  const publicShareToken = getPublicShareToken();

  let theme = $state<Theme>(getInitialTheme());
  let checkingAuth = $state(!publicShareToken);
  let authenticatedUser = $state<string | null>(null);
  let maxUploadBytes = $state(100 * 1024 * 1024);
  let maxUploadMB = $state(100);

  let loginUsername = $state('');
  let loginPassword = $state('');
  let showLoginPassword = $state(false);
  let loginError = $state('');
  let loginNotice = $state('');
  let loggingIn = $state(false);

  // Read initial URL filters & text shared from another app
  const initParams = new URLSearchParams(window.location.search);
  const shared = readSharedText(document, initParams);
  let prefill = $state({ title: shared.title, body: shared.body });
  if (document.getElementById('stash-shared')) {
    window.history.replaceState(null, '', './'); // a reload must not send the share again
    loginNotice = shared.files
      ? 'Shared files cannot be kept while you are signed out. Sign in, then share them again.'
      : 'Sign in to save what you shared.';
  }
  let shareResult = $state(shared.files ? 'files_lost' : initParams.get('share_result'));
  const notice = $derived(shareResultMessage(shareResult, maxUploadMB));

  let filterType = $state(initParams.get('type') || '');
  let filterTag = $state((initParams.get('tag') || '').replace(/^#+/, '').toLowerCase());
  let searchQuery = $state(initParams.get('q') || '');
  let sortMode = $state<SortMode>(
    (['newest', 'updated', 'oldest', 'largest', 'title'] as const).includes(
      initParams.get('sort') as SortMode
    )
      ? (initParams.get('sort') as SortMode)
      : 'newest'
  );
  let page = $state(Math.max(1, parseInt(initParams.get('page') || '1', 10) || 1));

  function readStorage(key: string): string | null {
    try {
      return localStorage.getItem(key);
    } catch {
      return null;
    }
  }

  function writeStorage(key: string, value: string) {
    try {
      localStorage.setItem(key, value);
    } catch {
      // Ignore storage errors when storage is blocked or full.
    }
  }

  let viewMode = $state<'grid' | 'table'>(
    readStorage('stash-view') === 'table' ? 'table' : 'grid'
  );

  let items = $state<VaultItem[]>([]);
  let counts = $state<TypeCounts>({
    all: 0,
    snippets: 0,
    notes: 0,
    images: 0,
    documents: 0,
    media: 0,
    archives: 0,
    files: 0,
    secrets: 0,
  });
  let tags = $state<TagCount[]>([]);
  let hasMore = $state(false);
  let loading = $state(true);
  let error = $state('');
  let updatedAt = $state('');

  // The composer stays mounted while it holds a draft or an upload, even when it is not on screen.
  const hasPrefill = Boolean(shared.title || shared.body);
  let composerOpen = $state(hasPrefill);
  let composerMounted = $state(hasPrefill);

  let deleteTarget = $state<VaultItem | null>(null);
  let deleting = $state(false);
  let burnConfirm = $state<BurnConfirmIntent | null>(null);
  let editTarget = $state<VaultItem | null>(null);
  let qrTarget = $state<VaultItem | null>(null);
  let shareTarget = $state<VaultItem | null>(null);
  let vaultModalOpen = $state(false);
  let lightboxState = $state<{ images: LightboxImage[]; index: number } | null>(null);
  let headerMenuOpen = $state(false);
  let headerMenuWrapEl = $state<HTMLDivElement | null>(null);

  const anyDialogOpen = $derived(
    !publicShareToken &&
      Boolean(
        (composerOpen && authenticatedUser) ||
          deleteTarget ||
          burnConfirm ||
          (editTarget && authenticatedUser) ||
          qrTarget ||
          shareTarget ||
          vaultModalOpen ||
          lightboxState
      )
  );

  $effect(() => {
    if (!anyDialogOpen) return;
    const html = document.documentElement;
    const body = document.body;
    const scrollbarWidth = window.innerWidth - html.clientWidth;
    const prevHtmlOverflow = html.style.overflow;
    const prevBodyOverflow = body.style.overflow;
    const prevBodyPaddingRight = body.style.paddingRight;

    html.style.overflow = 'hidden';
    body.style.overflow = 'hidden';
    if (scrollbarWidth > 0) {
      const currentPadding = parseFloat(getComputedStyle(body).paddingRight) || 0;
      body.style.paddingRight = `${currentPadding + scrollbarWidth}px`;
    }

    return () => {
      html.style.overflow = prevHtmlOverflow;
      body.style.overflow = prevBodyOverflow;
      body.style.paddingRight = prevBodyPaddingRight;
    };
  });

  let globalDragging = $state(false);
  let dragDepth = 0;

  let toastMsg = $state('');
  let toastTimer: ReturnType<typeof setTimeout> | null = null;
  let searchTimer: ReturnType<typeof setTimeout> | null = null;

  let searchInputEl = $state<HTMLInputElement | null>(null);
  let composerRef = $state<ComposerForm | null>(null);
  let editRef = $state<EditModal | null>(null);
  let collectionRef = $state<ItemCollection | null>(null);

  const filterTabs = $derived([
    { id: '', label: 'All', count: counts.all },
    { id: 'snippet', label: 'Snippets', count: counts.snippets },
    { id: 'note', label: 'Notes', count: counts.notes },
    { id: 'secret', label: 'Secrets', count: counts.secrets },
    { id: 'file', label: 'Files', count: counts.files },
    { id: 'image', label: 'Images', count: counts.images },
    { id: 'document', label: 'Docs', count: counts.documents },
    { id: 'media', label: 'Media', count: counts.media },
    { id: 'archive', label: 'Archives', count: counts.archives },
  ]);

  function notify(msg: string) {
    toastMsg = msg;
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      toastMsg = '';
    }, 2200);
  }

  function toggleTheme() {
    theme = theme === 'light' ? 'dark' : 'light';
    applyTheme(theme);
  }

  function setViewMode(mode: 'grid' | 'table') {
    viewMode = mode;
    writeStorage('stash-view', mode);
  }

  function openComposer() {
    composerMounted = true;
    composerOpen = true;
  }

  function discardComposer() {
    composerOpen = false;
    composerMounted = false;
    prefill = { title: '', body: '' };
  }

  function closeComposer() {
    const status = composerRef?.status() ?? 'empty';
    if (status === 'empty') {
      discardComposer();
      return;
    }
    composerOpen = false;
    notify(status === 'saving' ? 'Still saving in the background' : 'Draft kept. Open New to continue');
  }

  function showLogin() {
    loadSeq++; // ignore responses that are still on their way
    authenticatedUser = null;
    items = [];
    deleteTarget = null;
    burnConfirm = null;
    qrTarget = null;
    shareTarget = null;
    vaultModalOpen = false;
    lightboxState = null;
    headerMenuOpen = false;
  }

  /** The session ended on its own: ask to sign in again, but keep whatever was being written. */
  function handleUnauthorized() {
    const hasDraft = composerRef ? composerRef.status() !== 'empty' : false;
    const hasEdit = editRef?.isDirty() ?? false;
    if (!hasDraft) discardComposer();
    if (!hasEdit) editTarget = null;
    if (hasDraft || hasEdit) {
      loginNotice = 'Your session has ended. Sign in to continue; your unsaved text is still here.';
    }
    showLogin();
  }

  function syncUrlState() {
    if (publicShareToken) return;
    const sp = new URLSearchParams();
    if (filterType) sp.set('type', filterType);
    if (searchQuery.trim()) sp.set('q', searchQuery.trim());
    if (filterTag) sp.set('tag', filterTag);
    if (sortMode !== 'newest') sp.set('sort', sortMode);
    if (page > 1) sp.set('page', String(page));
    const qs = sp.toString();
    const nextUrl = `${window.location.pathname}${qs ? `?${qs}` : ''}`;
    window.history.replaceState(null, '', nextUrl);
  }

  function fetchPage() {
    return fetchItems({
      type: filterType,
      q: searchQuery,
      tag: filterTag,
      sort: sortMode,
      page,
    });
  }

  let loadSeq = 0;

  async function loadItems() {
    if (!authenticatedUser) return;
    // Responses can arrive out of order; only the newest request may change what is shown.
    const seq = ++loadSeq;
    try {
      error = '';
      let res = await fetchPage();
      // The page may be gone, for example after deleting its last item: go back one, else to the first.
      for (const earlier of [page - 1, 1]) {
        if (seq !== loadSeq || res.items?.length || page <= 1) break;
        page = earlier;
        res = await fetchPage();
      }
      if (seq !== loadSeq) return;
      items = res.items ?? [];
      counts = res.counts ?? counts;
      tags = res.tags ?? [];
      hasMore = Boolean(res.hasMore);
      updatedAt = `Updated ${new Date().toLocaleTimeString()}`;
      syncUrlState();
    } catch (err) {
      if (seq !== loadSeq) return;
      if (err instanceof UnauthorizedError) {
        handleUnauthorized();
        return;
      }
      error = err instanceof Error ? err.message : String(err);
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  async function handleLogin(e: SubmitEvent) {
    e.preventDefault();
    loginError = '';
    loggingIn = true;
    try {
      const sess = await login(loginUsername.trim(), loginPassword);
      authenticatedUser = sess.username;
      maxUploadBytes = sess.maxUploadBytes || maxUploadBytes;
      maxUploadMB = sess.maxUploadMB || maxUploadMB;
      loginPassword = '';
      loginNotice = '';
      loading = true;
      await loadItems();
    } catch (err) {
      loginError = err instanceof Error ? err.message : String(err);
    } finally {
      loggingIn = false;
    }
  }

  async function handleLogout() {
    const hasDraft = composerRef ? composerRef.status() !== 'empty' : false;
    if (hasDraft && !window.confirm('Log out and discard your unsaved entry?')) return;
    try {
      await logout();
    } catch (err) {
      const reason = err instanceof Error ? err.message : String(err);
      error = `Could not log out (${reason}). You are still signed in on this device.`;
      notify('Logout failed. You are still signed in');
      return;
    }
    discardComposer();
    editTarget = null;
    showLogin();
    loginPassword = '';
  }

  function selectType(nextType: string) {
    filterType = nextType;
    page = 1;
    loadItems();
  }

  function selectTag(nextTag: string) {
    filterTag = filterTag === nextTag ? '' : nextTag;
    page = 1;
    loadItems();
  }

  function handleSearchInput() {
    page = 1;
    if (searchTimer) clearTimeout(searchTimer);
    searchTimer = setTimeout(() => {
      loadItems();
    }, 180);
  }

  function clearSearch() {
    searchQuery = '';
    page = 1;
    loadItems();
    searchInputEl?.focus();
  }

  function changePage(nextPage: number) {
    page = Math.max(1, nextPage);
    loadItems();
    window.scrollTo({ top: 0, behavior: 'smooth' });
  }

  async function confirmDelete() {
    if (!deleteTarget || deleting) return;
    deleting = true;
    try {
      await deleteItem(deleteTarget.id);
      deleteTarget = null;
      notify('Deleted item');
      await loadItems();
    } catch (err) {
      if (err instanceof UnauthorizedError) {
        handleUnauthorized();
        return;
      }
      error = err instanceof Error ? err.message : String(err);
    } finally {
      deleting = false;
    }
  }

  async function confirmBurnAction() {
    if (!burnConfirm) return;
    const intent = burnConfirm;
    burnConfirm = null;
    if (intent.kind === 'reveal') {
      await collectionRef?.executeBurnReveal(intent.item);
    } else if (intent.kind === 'copy') {
      await collectionRef?.executeBurnCopy(intent.item);
    } else if (intent.kind === 'download') {
      notify('Downloading & burning item...');
      submitBurnDownload(intent.url);
      setTimeout(() => {
        loadItems();
      }, 1200);
    }
  }

  function makePasteFilename(file: File): string {
    if (file.name && file.name !== 'image.png' && file.name !== 'blob') {
      return file.name;
    }
    const now = new Date();
    const pad = (n: number) => String(n).padStart(2, '0');
    const stamp = `${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(
      now.getHours()
    )}${pad(now.getMinutes())}${pad(now.getSeconds())}`;
    const ext = ((file.type && file.type.split('/')[1]) || 'png').replace(/[^a-z0-9]/gi, '');
    return `paste-${stamp}.${ext || 'bin'}`;
  }

  async function ensureComposerMounted(): Promise<ComposerForm | null> {
    openComposer();
    await tick();
    return composerRef;
  }

  function hasFilesDrag(e: DragEvent): boolean {
    return Boolean(e.dataTransfer && Array.from(e.dataTransfer.types || []).includes('Files'));
  }

  onMount(() => {
    applyTheme(theme);

    const onPaste = async (e: ClipboardEvent) => {
      if (!authenticatedUser || publicShareToken) return;
      const pasted = Array.from(e.clipboardData?.items || [])
        .filter((it) => it.kind === 'file')
        .map((it) => it.getAsFile())
        .filter((f) => f !== null);
      if (!pasted.length) return;
      const inTextField =
        e.target instanceof HTMLTextAreaElement ||
        (e.target instanceof HTMLInputElement && /^(text|search|password)$/.test(e.target.type));
      const text = e.clipboardData?.getData('text/plain') || '';
      if (isTextPaste(text, pasted, inTextField)) return;
      e.preventDefault();
      const files = pasted.map((f) => new File([f], makePasteFilename(f), { type: f.type }));
      const comp = await ensureComposerMounted();
      if (!comp?.stageFiles(files)) return;
      notify(files.length > 1 ? `Staged ${files.length} pasted files` : 'Staged pasted image');
    };
    document.addEventListener('paste', onPaste);

    if (!publicShareToken) {
      (async () => {
        try {
          const sess = await checkSession();
          if (sess?.authenticated) {
            if (shareResult === 'saved') notify('Saved to stash');
            authenticatedUser = sess.username;
            maxUploadBytes = sess.maxUploadBytes || maxUploadBytes;
            maxUploadMB = sess.maxUploadMB || maxUploadMB;
            await loadItems();
          }
        } catch (err) {
          loginError = err instanceof Error ? err.message : String(err);
        } finally {
          checkingAuth = false;
        }
      })();
    }

    return () => {
      document.removeEventListener('paste', onPaste);
    };
  });
</script>

<svelte:window
  onclick={(e) => {
    if (headerMenuOpen && headerMenuWrapEl && !headerMenuWrapEl.contains(e.target as Node)) {
      headerMenuOpen = false;
    }
  }}
  ondragenter={(e) => {
    if (!authenticatedUser || publicShareToken || !hasFilesDrag(e)) return;
    dragDepth++;
    globalDragging = true;
  }}
  ondragover={(e) => {
    if (!authenticatedUser || publicShareToken || !hasFilesDrag(e)) return;
    e.preventDefault();
  }}
  ondragleave={(e) => {
    if (!authenticatedUser || publicShareToken || !hasFilesDrag(e)) return;
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0) globalDragging = false;
  }}
  ondrop={async (e) => {
    dragDepth = 0;
    globalDragging = false;
    if (!authenticatedUser || publicShareToken || !hasFilesDrag(e)) return;
    if (e.defaultPrevented) return; // the composer's own drop area took the files
    e.preventDefault();
    const comp = await ensureComposerMounted();
    if (await comp?.handleDataTransfer(e.dataTransfer)) notify('Staged dropped file(s)');
  }}
  onkeydown={(e) => {
    if (e.key === 'Escape') {
      if (lightboxState) {
        lightboxState = null;
        return;
      }
      if (burnConfirm) {
        burnConfirm = null;
        return;
      }
      if (deleteTarget) {
        deleteTarget = null;
        return;
      }
      if (editTarget && authenticatedUser) {
        editRef?.requestClose();
        return;
      }
      if (qrTarget) {
        qrTarget = null;
        return;
      }
      if (shareTarget) {
        shareTarget = null;
        return;
      }
      if (vaultModalOpen) {
        vaultModalOpen = false;
        return;
      }
      if (composerOpen && authenticatedUser) {
        closeComposer();
        return;
      }
      if (headerMenuOpen) {
        headerMenuOpen = false;
        return;
      }
    }

    if (!authenticatedUser || publicShareToken || anyDialogOpen) return;
    const tag = (e.target as HTMLElement | null)?.tagName || '';
    const inField = tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT';
    if (!inField && !e.ctrlKey && !e.metaKey && !e.altKey) {
      if (e.key === '/') {
        e.preventDefault();
        searchInputEl?.focus();
      } else if (e.key === 'n' || e.key === 'N') {
        e.preventDefault();
        openComposer();
      }
    }
  }}
/>

{#if publicShareToken}
  <ShareView token={publicShareToken} {theme} onToggleTheme={toggleTheme} />
{:else}
  {#if globalDragging}
    <div class="drop-overlay" aria-hidden="true">
      <div class="drop-card">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
          <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" />
          <polyline points="17 8 12 3 7 8" />
          <line x1="12" y1="3" x2="12" y2="15" />
        </svg>
        <strong>Drop files or folders anywhere</strong>
        <span>Encrypted at rest with AES-256-GCM</span>
      </div>
    </div>
  {/if}

  <header class="app-header">
    <div class="brand">
      <svg class="brand-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
        <rect x="3" y="11" width="18" height="11" rx="2" />
        <path d="M7 11V7a5 5 0 0 1 10 0v4" />
      </svg>
      <h1>stash</h1>
      <span class="badge ok enc-badge">AES-256</span>
    </div>

    <div class="header-controls">
      {#if authenticatedUser}
        <button
          type="button"
          class="btn-primary new-btn desktop-only"
          onclick={openComposer}
          aria-label="New vault entry"
          title="New entry (N)"
        >
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round">
            <line x1="12" y1="5" x2="12" y2="19" />
            <line x1="5" y1="12" x2="19" y2="12" />
          </svg>
          <span>New</span>
        </button>

        <span class="header-divider desktop-only" aria-hidden="true"></span>

        <div class="view-toggle" role="group" aria-label="View mode">
          <button
            type="button"
            class:active={viewMode === 'grid'}
            onclick={() => setViewMode('grid')}
            aria-label="Card view"
            title="Card view"
          >
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <rect x="3" y="3" width="7" height="7" rx="1" />
              <rect x="14" y="3" width="7" height="7" rx="1" />
              <rect x="3" y="14" width="7" height="7" rx="1" />
              <rect x="14" y="14" width="7" height="7" rx="1" />
            </svg>
          </button>
          <button
            type="button"
            class:active={viewMode === 'table'}
            onclick={() => setViewMode('table')}
            aria-label="Table view"
            title="Table view"
          >
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <rect x="3" y="4" width="18" height="16" rx="2" />
              <line x1="3" y1="10" x2="21" y2="10" />
              <line x1="9" y1="10" x2="9" y2="20" />
            </svg>
          </button>
        </div>

        <button
          type="button"
          class="icon-btn"
          onclick={loadItems}
          aria-label="Refresh items"
          title="Refresh"
        >
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <path d="M21 12a9 9 0 1 1-2.64-6.36" />
            <polyline points="21 3 21 9 15 9" />
          </svg>
        </button>

        <span class="header-divider desktop-only" aria-hidden="true"></span>

        <button
          type="button"
          class="icon-btn desktop-only"
          onclick={toggleTheme}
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

        <button
          type="button"
          class="icon-btn desktop-only"
          onclick={() => (vaultModalOpen = true)}
          aria-label="Vault status and settings"
          title="Vault status & backup"
        >
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <circle cx="12" cy="12" r="3" />
            <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z" />
          </svg>
        </button>

        <button
          type="button"
          class="logout-btn btn-danger-outline desktop-only"
          onclick={handleLogout}
          aria-label="Logout"
          title="Logout"
        >
          <svg class="logout-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4" />
            <polyline points="16 17 21 12 16 7" />
            <line x1="21" y1="12" x2="9" y2="12" />
          </svg>
          <span>Logout</span>
        </button>

        <div class="mobile-menu-wrap" bind:this={headerMenuWrapEl}>
          <button
            type="button"
            class="icon-btn"
            class:active={headerMenuOpen}
            onclick={() => (headerMenuOpen = !headerMenuOpen)}
            aria-label="More options"
            aria-haspopup="menu"
            aria-expanded={headerMenuOpen}
            title="Menu"
          >
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <circle cx="12" cy="5" r="1.2" fill="currentColor" />
              <circle cx="12" cy="12" r="1.2" fill="currentColor" />
              <circle cx="12" cy="19" r="1.2" fill="currentColor" />
            </svg>
          </button>

          {#if headerMenuOpen}
            <div class="mobile-menu" role="menu">
              <button
                type="button"
                class="menu-item"
                role="menuitem"
                onclick={() => {
                  headerMenuOpen = false;
                  vaultModalOpen = true;
                }}
              >
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                  <circle cx="12" cy="12" r="3" />
                  <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z" />
                </svg>
                <span>Vault &amp; Security</span>
              </button>

              <button
                type="button"
                class="menu-item"
                role="menuitem"
                onclick={() => {
                  headerMenuOpen = false;
                  toggleTheme();
                }}
              >
                {#if theme === 'light'}
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                    <path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z" />
                  </svg>
                  <span>Dark mode</span>
                {:else}
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                    <circle cx="12" cy="12" r="4" />
                    <path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41" />
                  </svg>
                  <span>Light mode</span>
                {/if}
              </button>

              <div class="menu-sep" role="separator"></div>

              <button
                type="button"
                class="menu-item danger"
                role="menuitem"
                onclick={() => {
                  headerMenuOpen = false;
                  handleLogout();
                }}
              >
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                  <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4" />
                  <polyline points="16 17 21 12 16 7" />
                  <line x1="21" y1="12" x2="9" y2="12" />
                </svg>
                <span>Logout</span>
              </button>
            </div>
          {/if}
        </div>
      {:else}
        <button
          type="button"
          class="icon-btn"
          onclick={toggleTheme}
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
      {/if}
    </div>
  </header>

  <main class="app-main">
    {#if checkingAuth}
      <div class="auth-wrap">
        <div class="auth-card">Checking session...</div>
      </div>
    {:else if !authenticatedUser}
      <div class="auth-wrap">
        <form class="auth-card" onsubmit={handleLogin}>
          <div>
            <h2>Sign in to stash</h2>
            <p class="auth-sub">Personal encrypted vault</p>
          </div>

          {#if loginNotice}
            <div class="auth-notice" role="status">{loginNotice}</div>
          {/if}
          {#if loginError}
            <div class="auth-error" role="alert">{loginError}</div>
          {/if}

          <label>
            <span>Username</span>
            <input
              bind:value={loginUsername}
              type="text"
              autocomplete="username"
              placeholder="admin"
              required
            />
          </label>

          <label>
            <span>Password</span>
            <div class="pw-field">
              <input
                bind:value={loginPassword}
                type={showLoginPassword ? 'text' : 'password'}
                autocomplete="current-password"
                required
              />
              <button
                type="button"
                class="icon-btn pw-btn"
                onclick={() => (showLoginPassword = !showLoginPassword)}
                aria-label={showLoginPassword ? 'Hide password' : 'Show password'}
                title={showLoginPassword ? 'Hide password' : 'Show password'}
              >
                {#if showLoginPassword}
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                    <path d="M17.94 17.94A10.07 10.07 0 0 1 12 20c-7 0-11-8-11-8a18.45 18.45 0 0 1 5.06-5.94M9.9 4.24A9.12 9.12 0 0 1 12 4c7 0 11 8 11 8a18.5 18.5 0 0 1-2.16 3.19m-6.72-1.07a3 3 0 1 1-4.24-4.24" />
                    <line x1="1" y1="1" x2="23" y2="23" />
                  </svg>
                {:else}
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                    <path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z" />
                    <circle cx="12" cy="12" r="3" />
                  </svg>
                {/if}
              </button>
            </div>
          </label>

          <button type="submit" class="btn-primary submit-auth" disabled={loggingIn}>
            {loggingIn ? 'Signing in...' : 'Sign in'}
          </button>
        </form>
      </div>
    {:else}
      <section class="feed-section">
          <div class="toolbar">
            <div class="search-wrap">
              <svg class="search-ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <circle cx="11" cy="11" r="8" />
                <line x1="21" y1="21" x2="16.65" y2="16.65" />
              </svg>
              <input
                bind:this={searchInputEl}
                bind:value={searchQuery}
                type="search"
                placeholder="Search title, filename, or tags..."
                aria-label="Search vault"
                oninput={handleSearchInput}
              />
              {#if searchQuery}
                <button
                  type="button"
                  class="clear-search"
                  onclick={clearSearch}
                  aria-label="Clear search"
                  title="Clear search"
                >
                  ✕
                </button>
              {/if}
            </div>

            <select
              bind:value={sortMode}
              class="sort-select"
              aria-label="Sort items"
              onchange={() => {
                page = 1;
                loadItems();
              }}
            >
              <option value="newest">Newest</option>
              <option value="updated">Updated</option>
              <option value="oldest">Oldest</option>
              <option value="largest">Largest</option>
              <option value="title">Title A-Z</option>
            </select>
          </div>

          <div class="chips-scroll" role="tablist" aria-label="Filter by type">
            {#each filterTabs as tab (tab.id)}
              {#if tab.id === '' || tab.id === 'snippet' || tab.id === 'note' || tab.id === 'secret' || tab.id === 'file' || tab.count > 0 || filterType === tab.id}
                <button
                  type="button"
                  role="tab"
                  aria-selected={filterType === tab.id}
                  class="filter-chip"
                  class:active={filterType === tab.id}
                  onclick={() => selectType(tab.id)}
                >
                  <span>{tab.label}</span>
                  <span class="chip-cnt mono">{tab.count}</span>
                </button>
              {/if}
            {/each}
          </div>

          {#if tags.length > 0 || filterTag}
            <div class="chips-scroll tags-scroll" aria-label="Filter by tag">
              {#if filterTag}
                <button
                  type="button"
                  class="tag-filter clear mono"
                  onclick={() => selectTag(filterTag)}
                >
                  ✕ #{filterTag}
                </button>
              {/if}
              {#each tags as tg (tg.name)}
                <button
                  type="button"
                  class="tag-filter mono"
                  class:active={filterTag === tg.name}
                  onclick={() => selectTag(tg.name)}
                >
                  #{tg.name} <span class="chip-cnt">{tg.count}</span>
                </button>
              {/each}
            </div>
          {/if}

          {#if notice}
            <div class="notice" role="alert">
              <span>{notice}</span>
              <button type="button" onclick={() => (shareResult = null)}>Dismiss</button>
            </div>
          {/if}

          <div class="meta-bar">
            <span>
              {#if error}
                <span class="meta-err">Error: {error}</span>
              {:else if loading}
                Loading vault...
              {:else}
                {items.length} item{items.length === 1 ? '' : 's'} shown ({counts.all} matching)
              {/if}
            </span>
            <span>{updatedAt}</span>
          </div>

          {#if loading}
            <div class="empty-card">Loading...</div>
          {:else if items.length === 0}
            <div class="empty-card">
              {#if searchQuery || filterType || filterTag}
                No matching items found.
              {:else}
                Your stash is empty. Tap <strong>New</strong> to encrypt a snippet, note, secret, or file.
              {/if}
            </div>
          {:else}
            <ItemCollection
              bind:this={collectionRef}
              {items}
              {viewMode}
              activeTag={filterTag}
              onSelectTag={selectTag}
              onEdit={(it) => (editTarget = it)}
              onConfirmDelete={(it) => (deleteTarget = it)}
              onConfirmBurn={(intent) => (burnConfirm = intent)}
              onOpenQR={(it) => (qrTarget = it)}
              onOpenShare={(it) => (shareTarget = it)}
              onOpenLightbox={(images, index) => (lightboxState = { images, index })}
              onRefresh={loadItems}
              onUnauthorized={handleUnauthorized}
              onNotify={notify}
            />
          {/if}

          {#if page > 1 || hasMore}
            <nav class="pager" aria-label="Pagination">
              <button
                type="button"
                disabled={page <= 1}
                onclick={() => changePage(page - 1)}
              >
                Newer
              </button>
              <span class="mono pager-info">Page {page}</span>
              <button
                type="button"
                disabled={!hasMore}
                onclick={() => changePage(page + 1)}
              >
                Older
              </button>
            </nav>
          {/if}
      </section>

      {#if !composerOpen}
        <button
          type="button"
          class="btn-primary mobile-fab"
          onclick={openComposer}
          aria-label="New vault entry"
          title="New entry"
        >
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round">
            <line x1="12" y1="5" x2="12" y2="19" />
            <line x1="5" y1="12" x2="19" y2="12" />
          </svg>
        </button>
      {/if}
    {/if}
  </main>

  {#if composerMounted}
    <div
      class="modal-backdrop"
      role="presentation"
      hidden={!composerOpen || !authenticatedUser}
      onclick={(e) => {
        if (e.target === e.currentTarget) closeComposer();
      }}
    >
      <div class="modal modal-wide" role="dialog" aria-modal="true" aria-label="New vault entry">
        <ComposerForm
          bind:this={composerRef}
          {maxUploadBytes}
          {maxUploadMB}
          initialTitle={prefill.title}
          initialBody={prefill.body}
          onSaved={() => {
            page = 1;
            loadItems();
          }}
          onUnauthorized={handleUnauthorized}
          onNotify={notify}
          onClose={closeComposer}
        />
      </div>
    </div>
  {/if}

  {#if deleteTarget}
    <div
      class="modal-backdrop"
      role="presentation"
      onclick={(e) => {
        if (e.target === e.currentTarget) deleteTarget = null;
      }}
    >
      <div class="modal" role="dialog" aria-modal="true" aria-labelledby="del-title">
        <div class="modal-head">
          <h2 id="del-title">Delete {deleteTarget.type}</h2>
        </div>
        <p class="confirm-text">
          Permanently delete
          <strong class="mono">
            {deleteTarget.title || deleteTarget.filename || `Item #${deleteTarget.id}`}
          </strong>
          and its encrypted data?
        </p>
        <div class="modal-actions">
          <button type="button" onclick={() => (deleteTarget = null)}>Cancel</button>
          <button type="button" class="btn-danger" disabled={deleting} onclick={confirmDelete}>
            {deleting ? 'Deleting...' : 'Delete'}
          </button>
        </div>
      </div>
    </div>
  {/if}

  {#if burnConfirm}
    <div
      class="modal-backdrop"
      role="presentation"
      onclick={(e) => {
        if (e.target === e.currentTarget) burnConfirm = null;
      }}
    >
      <div class="modal" role="dialog" aria-modal="true" aria-labelledby="burn-title">
        <div class="modal-head">
          <h2 id="burn-title">Burn after reading</h2>
        </div>
        <p class="confirm-text">
          {burnConfirm.kind === 'download'
            ? 'Downloading'
            : burnConfirm.kind === 'copy'
              ? 'Copying'
              : 'Revealing'}
          <strong class="mono">
            {burnConfirm.item.title || burnConfirm.item.filename || `Item #${burnConfirm.item.id}`}
          </strong>
          will immediately and permanently erase it from server storage.
        </p>
        <div class="modal-actions">
          <button type="button" onclick={() => (burnConfirm = null)}>Cancel</button>
          <button type="button" class="btn-danger" onclick={confirmBurnAction}>
            {burnConfirm.kind === 'download'
              ? 'Download & Burn'
              : burnConfirm.kind === 'copy'
                ? 'Copy & Burn'
                : 'Reveal & Burn'}
          </button>
        </div>
      </div>
    </div>
  {/if}

  {#if editTarget}
    <EditModal
      bind:this={editRef}
      item={editTarget}
      hidden={!authenticatedUser}
      onClose={() => (editTarget = null)}
      onSaved={() => {
        if (editTarget) collectionRef?.hideRevealed(editTarget.id);
        editTarget = null;
        notify('Updated item');
        loadItems();
      }}
      onUnauthorized={handleUnauthorized}
    />
  {/if}

  {#if qrTarget}
    <QRModal
      item={qrTarget}
      onClose={() => (qrTarget = null)}
      onUnauthorized={handleUnauthorized}
      onNotify={notify}
    />
  {/if}

  {#if shareTarget}
    <ShareModal
      item={shareTarget}
      onClose={() => (shareTarget = null)}
      onUnauthorized={handleUnauthorized}
      onNotify={notify}
    />
  {/if}

  {#if vaultModalOpen}
    <VaultModal
      onClose={() => (vaultModalOpen = false)}
      onUnauthorized={handleUnauthorized}
      onNotify={notify}
    />
  {/if}

  {#if lightboxState}
    <LightboxModal
      images={lightboxState.images}
      initialIndex={lightboxState.index}
      onClose={() => (lightboxState = null)}
    />
  {/if}

  {#if toastMsg}
    <div class="toast" role="status" aria-live="polite">{toastMsg}</div>
  {/if}
{/if}

<style>
  .app-header {
    position: sticky;
    top: 0;
    z-index: 30;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 10px 12px;
    background: var(--surface);
    border-bottom: 1px solid var(--border);
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
  }
  .brand-icon {
    width: 18px;
    height: 18px;
    color: var(--blue);
    flex-shrink: 0;
  }
  .brand h1 {
    margin: 0;
    font-size: 16px;
    font-weight: 600;
    letter-spacing: 0.2px;
  }
  .enc-badge {
    display: none;
  }
  .header-controls {
    display: flex;
    align-items: center;
    gap: 6px;
  }
  .desktop-only {
    display: none;
  }
  .header-divider {
    width: 1px;
    height: 20px;
    background: var(--border);
    margin: 0 2px;
    flex-shrink: 0;
  }
  .new-btn {
    padding: 6px 11px;
  }
  .new-btn svg {
    width: 14px;
    height: 14px;
  }
  .view-toggle {
    display: inline-flex;
    border: 1px solid var(--border);
    border-radius: 6px;
    overflow: hidden;
  }
  .view-toggle button {
    border: none;
    border-radius: 0;
    padding: 7px 8px;
    min-width: 34px;
  }
  .view-toggle button + button {
    border-left: 1px solid var(--border);
  }
  .view-toggle button svg {
    width: 15px;
    height: 15px;
    display: block;
  }
  .view-toggle button.active {
    background: var(--blue);
    color: #fff;
  }
  .logout-btn {
    padding: 6px 10px;
  }
  .logout-ico {
    width: 15px;
    height: 15px;
    display: block;
    flex-shrink: 0;
  }
  .mobile-menu-wrap {
    position: relative;
  }
  .mobile-menu {
    position: absolute;
    top: calc(100% + 6px);
    right: 0;
    min-width: 184px;
    background: var(--surface);
    border: 1px solid var(--card-border);
    border-radius: 8px;
    padding: 6px;
    display: flex;
    flex-direction: column;
    gap: 2px;
    box-shadow: 0 10px 28px rgba(0, 0, 0, 0.35);
    z-index: 40;
  }
  .menu-item {
    width: 100%;
    justify-content: flex-start;
    gap: 10px;
    border: none;
    background: transparent;
    padding: 8px 10px;
    min-height: 36px;
    font-size: 13px;
    color: var(--text);
    border-radius: 6px;
  }
  .menu-item:hover:not(:disabled) {
    background: var(--btn-bg);
  }
  .menu-item svg {
    width: 16px;
    height: 16px;
    flex-shrink: 0;
    color: var(--muted);
  }
  .menu-item.danger {
    color: var(--red);
  }
  .menu-item.danger svg {
    color: var(--red);
  }
  .menu-sep {
    height: 1px;
    background: var(--border);
    margin: 4px 2px;
  }

  .app-main {
    padding: 12px 12px calc(76px + env(safe-area-inset-bottom));
    max-width: 1280px;
    margin: 0 auto;
  }

  /* Auth card (matches mmanager) */
  .auth-wrap {
    display: flex;
    justify-content: center;
    padding-top: 40px;
  }
  .auth-card {
    width: 100%;
    max-width: 350px;
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 8px;
    padding: 22px 18px;
    display: flex;
    flex-direction: column;
    gap: 14px;
  }
  .auth-card h2 {
    margin: 0;
    font-size: 16px;
    font-weight: 600;
  }
  .auth-sub {
    margin: 3px 0 0;
    font-size: 12px;
    color: var(--muted);
  }
  .auth-card label {
    display: flex;
    flex-direction: column;
    gap: 6px;
    font-size: 12px;
    color: var(--muted);
  }
  .pw-field {
    display: flex;
    gap: 6px;
  }
  .pw-field input {
    flex: 1;
    min-width: 0;
  }
  .pw-btn {
    flex-shrink: 0;
  }
  .submit-auth {
    margin-top: 2px;
    width: 100%;
    padding: 9px 12px;
  }
  .auth-notice {
    color: var(--text);
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 8px 10px;
    font-size: 12px;
  }
  .notice {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    border: 1px solid var(--border);
    border-left: 3px solid var(--red);
    border-radius: 6px;
    padding: 8px 10px;
    font-size: 13px;
  }
  .auth-error {
    color: var(--red);
    background: rgba(239, 68, 68, 0.12);
    border: 1px solid rgba(239, 68, 68, 0.3);
    border-radius: 6px;
    padding: 8px 10px;
    font-size: 12px;
  }

  /* Workspace & Filters */
  .feed-section {
    display: flex;
    flex-direction: column;
    gap: 12px;
    min-width: 0;
  }
  .toolbar {
    display: grid;
    grid-template-columns: 1fr auto;
    gap: 8px;
  }
  .search-wrap {
    position: relative;
    display: flex;
    align-items: center;
    min-width: 0;
  }
  .search-ico {
    position: absolute;
    left: 10px;
    width: 15px;
    height: 15px;
    color: var(--muted);
    pointer-events: none;
  }
  .search-wrap input {
    width: 100%;
    padding-left: 32px;
    padding-right: 30px;
    background: var(--surface);
  }
  .clear-search {
    position: absolute;
    right: 4px;
    border: none;
    background: transparent;
    color: var(--muted);
    min-height: 28px;
    min-width: 28px;
    padding: 0;
  }
  .sort-select {
    background: var(--surface);
    max-width: 122px;
  }

  /* Horizontal touch-scroll filter chips on mobile */
  .chips-scroll {
    display: flex;
    gap: 6px;
    overflow-x: auto;
    scrollbar-width: none;
    -webkit-overflow-scrolling: touch;
    padding-bottom: 2px;
  }
  .chips-scroll::-webkit-scrollbar {
    display: none;
  }
  .filter-chip {
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 999px;
    padding: 5px 11px;
    min-height: 32px;
    font-size: 12px;
    color: var(--muted);
    flex-shrink: 0;
  }
  .filter-chip.active {
    background: var(--blue);
    border-color: var(--blue);
    color: #fff;
  }
  .chip-cnt {
    opacity: 0.8;
    font-size: 11px;
  }
  .tag-filter {
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 999px;
    padding: 3px 9px;
    min-height: 28px;
    font-size: 11px;
    color: var(--muted);
    flex-shrink: 0;
  }
  .tag-filter.active {
    background: var(--blue);
    border-color: var(--blue);
    color: #fff;
  }
  .tag-filter.clear {
    border-color: var(--blue);
    color: var(--blue);
  }

  .meta-bar {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    font-size: 12px;
    color: var(--muted);
  }
  .meta-err {
    color: var(--red);
  }
  .empty-card {
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 8px;
    text-align: center;
    color: var(--muted);
    padding: 32px 16px;
  }
  .pager {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 12px;
    margin-top: 6px;
  }
  .pager-info {
    color: var(--muted);
  }

  .mobile-fab {
    position: fixed;
    right: 16px;
    bottom: calc(16px + env(safe-area-inset-bottom));
    width: 50px;
    height: 50px;
    border-radius: 999px;
    padding: 0;
    z-index: 25;
    box-shadow: 0 4px 14px rgba(0, 0, 0, 0.35);
  }
  .mobile-fab svg {
    width: 22px;
    height: 22px;
  }

  .confirm-text {
    margin: 0;
    color: var(--muted);
    line-height: 1.5;
  }
  .confirm-text strong {
    color: var(--text);
    word-break: break-word;
  }

  .drop-overlay {
    position: fixed;
    inset: 0;
    background: rgba(15, 17, 23, 0.82);
    z-index: 80;
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 20px;
    pointer-events: none;
  }
  .drop-card {
    background: var(--surface);
    border: 2px dashed var(--blue);
    border-radius: 10px;
    padding: 28px 24px;
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 8px;
    text-align: center;
  }
  .drop-card svg {
    width: 32px;
    height: 32px;
    color: var(--blue);
  }
  .drop-card span {
    font-size: 12px;
    color: var(--muted);
  }

  .toast {
    position: fixed;
    left: 50%;
    bottom: calc(18px + env(safe-area-inset-bottom));
    transform: translateX(-50%);
    background: var(--surface);
    color: var(--text);
    border: 1px solid var(--blue);
    border-radius: 999px;
    padding: 7px 14px;
    font-size: 12px;
    font-weight: 500;
    z-index: 90;
    box-shadow: 0 4px 14px rgba(0, 0, 0, 0.3);
    white-space: nowrap;
  }

  @media (min-width: 640px) {
    .app-header {
      padding: 14px 24px;
    }
    .enc-badge {
      display: inline-flex;
    }
    .header-controls {
      gap: 8px;
    }
    .desktop-only {
      display: inline-flex;
    }
    .header-divider.desktop-only {
      display: block;
    }
    .mobile-menu-wrap {
      display: none;
    }
    .app-main {
      padding: 20px 24px 48px;
    }
    .auth-wrap {
      padding-top: 64px;
    }
    .auth-card {
      padding: 24px;
    }
    .sort-select {
      max-width: none;
    }
    .chips-scroll {
      flex-wrap: wrap;
      overflow-x: visible;
    }
    .view-toggle button {
      padding: 6px 8px;
      min-width: 32px;
    }
    .mobile-fab {
      display: none;
    }
  }
</style>
