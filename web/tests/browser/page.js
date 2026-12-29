// Loaded into the app by run.mjs. Runs one test per page load, then moves on to the next.
(() => {
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const $ = (sel, root = document) => root.querySelector(sel);
  const $$ = (sel, root = document) => [...root.querySelectorAll(sel)];
  const visible = (el) => Boolean(el?.checkVisibility());
  const post = (path, body) => fetch(`/__test/${path}`, { method: 'POST', body });
  const rules = (...list) => post('rules', JSON.stringify(list));

  async function until(what, f, ms = 5000) {
    for (const end = Date.now() + ms; Date.now() < end; await sleep(30)) {
      const v = f();
      if (v) return v;
    }
    throw new Error(`timed out waiting for ${what}`);
  }
  function same(what, got, want) {
    const [g, w] = [JSON.stringify(got), JSON.stringify(want)];
    if (g !== w) throw new Error(`${what}: got ${g}, want ${w}`);
  }

  // ---- the server, bypassing the UI
  const H = { 'X-Requested-With': 'stash', Accept: 'application/json' };
  async function add(fields) {
    const fd = new FormData();
    for (const [k, v] of Object.entries(fields)) fd.set(k, v);
    const res = await fetch('/api/items', { method: 'POST', headers: H, body: fd });
    if (!res.ok) throw new Error(`could not add an item: ${res.status}`);
    return (await res.json()).id;
  }
  const stored = async (query = '') => (await (await fetch(`/api/items?${query}`, { headers: H })).json()).items;
  const remove = (id) => fetch(`/api/items/${id}/delete`, { method: 'POST', headers: H });
  const signIn = () =>
    fetch('/api/auth/login', {
      method: 'POST',
      headers: { ...H, 'Content-Type': 'application/json' },
      body: JSON.stringify({ username: 'admin', password: 'ui-test' }),
    });

  // ---- the page
  const labelled = (label, root = document) => $$(`[aria-label="${label}"]`, root).find(visible);
  const button = (text, root = document) =>
    $$('button', root).find((b) => visible(b) && b.textContent.trim() === text);
  const cards = () => $$('article');
  const card = (text) => cards().find((c) => c.textContent.includes(text));
  const toast = () => $('.toast')?.textContent || '';
  const composer = () => $$('form.composer').find(visible);
  const text = () => $('textarea', composer());
  const editor = () => $$('.edit-form').find(visible);
  const save = () => $('button[type=submit]', composer()).click();
  const press = (key, on = document.body) =>
    on.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true }));
  function type(el, value) {
    el.value = value;
    el.dispatchEvent(new Event('input', { bubbles: true }));
  }
  async function refreshUntil(title) {
    labelled('Refresh items').click();
    return until(`card ${title}`, () => card(title));
  }
  async function openComposer() {
    if (!composer()) press('n');
    return until('the composer', composer);
  }
  async function signInByHand() {
    await until('the login form', () => $('input[type=password]'));
    type($('input[autocomplete=username]'), 'admin');
    type($('input[type=password]'), 'ui-test');
    button('Sign in').click();
    await until('the feed', () => labelled('Refresh items'));
  }
  let copied = null;
  const allowClipboard = () => (navigator.clipboard.writeText = async (t) => void (copied = t));
  function denyClipboard() {
    navigator.clipboard.writeText = () => Promise.reject(new Error('denied'));
    document.execCommand = () => false;
  }
  const transfer = (files, plain) => {
    const dt = new DataTransfer();
    if (plain) dt.setData('text/plain', plain);
    for (const f of files) dt.items.add(f);
    return dt;
  };
  function paste(on, dt) {
    const e = new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true });
    on.dispatchEvent(e);
    return e;
  }
  const txt = (name, body = name) => new File([body], name, { type: 'text/plain' });
  const png = () => new File([new Uint8Array(8)], 'image.png', { type: 'image/png' });

  // A test that loads another page returns 'continue' and is called again there with step + 1.
  const tests = {
    async 'copying an edited secret gives the new value'() {
      allowClipboard();
      await add({ type: 'secret', title: 'EDITED', body: 'old-password' });
      const c = await refreshUntil('EDITED');
      labelled('Reveal secret', c).click();
      await until('the secret', () => card('EDITED').textContent.includes('old-password'));
      labelled('Edit item', card('EDITED')).click();
      const ta = await until('the text', () => $('textarea', editor()));
      type(ta, 'new-password');
      button('Save changes').click();
      await until('the save', () => !editor() && toast() === 'Updated item');
      same('old value still on display', card('EDITED').textContent.includes('old-password'), false);
      labelled('Copy to clipboard', card('EDITED')).click();
      await until('the copy', () => copied);
      same('copied', copied, 'new-password');
    },

    async 'a secret changed elsewhere is copied as it is now'() {
      allowClipboard();
      const id = await add({ type: 'secret', title: 'ELSEWHERE', body: 'v1' });
      labelled('Reveal secret', await refreshUntil('ELSEWHERE')).click();
      await until('the secret', () => labelled('Hide secret'));
      await fetch(`/api/items/${id}/edit`, { method: 'POST', headers: H, body: new URLSearchParams({ body: 'v2' }) });
      labelled('Copy to clipboard', card('ELSEWHERE')).click();
      same('copied', await until('the copy', () => copied), 'v2');
    },

    async 'burned text is shown when it cannot be copied'() {
      denyClipboard();
      const id = await add({ type: 'secret', title: 'BURNED', body: 'the-only-copy', burn: '1' });
      labelled('Copy and burn', await refreshUntil('BURNED')).click();
      (await until('the question', () => button('Copy & Burn'))).click();
      await until('the text', () => card('BURNED').textContent.includes('the-only-copy'));
      same('claimed success', toast().startsWith('Could not copy'), true);
      same('still on the server', (await stored()).some((i) => i.id === id), false);
      await sleep(700); // the list used to be refreshed after a moment, removing the card
      same('text still shown', card('BURNED').textContent.includes('the-only-copy'), true);
    },

    async 'a refused copy is reported'() {
      denyClipboard();
      await add({ type: 'snippet', title: 'REFUSED', body: 'x' });
      labelled('Copy to clipboard', await refreshUntil('REFUSED')).click();
      await until('the message', () => toast().startsWith('Could not copy'));
    },

    async 'a damaged item is shown and can be deleted'() {
      const id = await add({ type: 'note', title: 'DAMAGED', body: 'x' });
      await add({ type: 'note', title: 'HEALTHY', body: 'x' });
      await post('damage', String(id));
      const c = await refreshUntil('DAMAGED');
      same('other item listed', Boolean(card('HEALTHY')), true);
      same('actions', $$('.card-actions button', c).map((b) => b.ariaLabel), ['Delete item']);
      labelled('Delete item', c).click();
      (await until('the question', () => button('Delete'))).click();
      await until('the deletion', () => !card('DAMAGED'));
    },

    async 'closing the composer keeps the draft'() {
      await openComposer();
      type(text(), 'long text');
      type($('[aria-label=Tags]', composer()), 'a, b');
      press('Escape');
      await until('the composer to close', () => !composer());
      await openComposer();
      same('after Escape', [text().value, $('[aria-label=Tags]', composer()).value], ['long text', 'a, b']);
      composer().closest('.modal-backdrop').click();
      await until('the composer to close', () => !composer());
      await openComposer();
      same('after a click outside', text().value, 'long text');
      button('Discard draft').click();
      await until('the composer to close', () => !composer());
      await openComposer();
      same('after discarding', text().value, '');
    },

    async 'a draft survives an expired session'() {
      await openComposer();
      type(text(), 'written before the session ended');
      await rules({ method: 'POST', url: '^/api/items$', status: 401, once: true });
      save();
      await until('the login form', () => $('input[type=password]'));
      same('composer on the login page', Boolean(composer()), false);
      same('told that the text is kept', document.body.innerText.includes('your unsaved text is still here'), true);
      await signInByHand();
      same('draft', (await until('the composer', composer)) && text().value, 'written before the session ended');
      save();
      await until('the save', () => !composer() && card('written before the session ended'));
    },

    async 'closing the edit dialog asks before losing changes'() {
      await add({ type: 'note', title: 'ASKS', body: 'original' });
      const open = async () => {
        labelled('Edit item', card('ASKS')).click();
        return until('the text', () => $('textarea', editor()));
      };
      await refreshUntil('ASKS');
      await open();
      press('Escape');
      await until('an unchanged item to close', () => !editor());
      const ta = await open();
      type(ta, 'changed');
      press('Escape');
      await until('the question', () => button('Discard'));
      button('Keep editing').click();
      await until('the question to go', () => !button('Discard'));
      editor().closest('.modal-backdrop').click();
      await until('the question', () => button('Discard'));
      same('text', $('textarea', editor()).value, 'changed');
      button('Discard').click();
      await until('the dialog to close', () => !editor());
      same('after discarding', (await open()).value, 'original');
    },

    async 'an edit survives an expired session'() {
      const id = await add({ type: 'note', title: 'EXPIRES', body: 'original' });
      labelled('Edit item', await refreshUntil('EXPIRES')).click();
      type(await until('the text', () => $('textarea', editor())), 'changed');
      await rules({ method: 'POST', url: '/edit$', status: 401, once: true });
      button('Save changes').click();
      await until('the login form', () => $('input[type=password]'));
      same('dialog on the login page', Boolean(editor()), false);
      await signInByHand();
      await until('the dialog', editor);
      button('Save changes').click();
      await until('the save', () => !editor());
      same('stored', await (await fetch(`/api/items/${id}/body`, { headers: H })).text(), 'changed');
    },

    async 'a finished upload does not close a composer in use'() {
      await openComposer();
      type(text(), 'first entry');
      await rules({ method: 'POST', url: '^/api/items$', delay: 1200, once: true });
      save();
      await sleep(100);
      press('Escape');
      await until('the composer to close', () => !composer());
      await openComposer();
      same('fields while saving', text().matches(':disabled'), true);
      paste(document.body, transfer([txt('late.txt')]));
      await until('a refusal', () => toast().startsWith('Wait'));
      await until('the save', () => !composer() && card('first entry'));
      await openComposer();
      same('next entry', text().value, '');
    },

    async 'only the newest search is shown'() {
      await add({ type: 'note', title: 'ALPHA', body: 'a' });
      await add({ type: 'note', title: 'BETA', body: 'b' });
      await rules({ method: 'GET', url: 'q=alpha', delay: 900 });
      const box = labelled('Search vault');
      type(box, 'alpha');
      await sleep(300);
      type(box, 'beta');
      await until('the result', () => cards().length === 1 && card('BETA'));
      await sleep(1100);
      same('after the late response', [cards().length, Boolean(card('BETA'))], [1, true]);
    },

    async 'copying file text copies all of it'() {
      allowClipboard();
      await add({ type: 'file', file: txt('long.txt', 'x'.repeat(100_000)) });
      labelled('Copy file text', await refreshUntil('long.txt')).click();
      same('characters', (await until('the copy', () => copied)).length, 100_000);
    },

    async 'retrying a partly failed upload adds no duplicates'() {
      await openComposer();
      paste(document.body, transfer([txt('dup1.txt'), txt('dup2.txt'), txt('dup3.txt')]));
      (await until('the files', () => $('.chk-row input'))).click();
      await rules({ method: 'POST', url: '^/api/items$', status: 500, skip: 1, once: true });
      save();
      await until('the error', () => $('.err-box')?.textContent.startsWith('Saved 1 of 3'));
      same('left to upload', $$('.staged-list input').map((i) => i.value), ['dup2.txt', 'dup3.txt']);
      save();
      await until('the save', () => !composer());
      same('stored', (await stored('q=dup')).map((i) => i.filename).sort(), ['dup1.txt', 'dup2.txt', 'dup3.txt']);
    },

    async 'text copied from a spreadsheet is pasted as text'() {
      await openComposer();
      const cells = paste(text(), transfer([png()], 'A1\tB1'));
      await sleep(100);
      same('left to the browser', [cells.defaultPrevented, Boolean($('.dropzone'))], [false, false]);
      const image = paste(text(), transfer([png()]));
      await until('the image to be staged', () => $('.staged-list li'));
      same('image taken by the app', image.defaultPrevented, true);
    },

    async 'a failed logout is not shown as a logout'() {
      await rules({ method: 'POST', url: '/logout$', status: 500, once: true });
      labelled('Logout').click();
      await until('the error', () => $('.meta-err')?.textContent.includes('still signed in'));
      same('login form', Boolean($('input[type=password]')), false);
      labelled('Logout').click();
      await until('the login form', () => $('input[type=password]'));
      same('session', (await fetch('/api/auth/me')).status, 401);
    },

    async 'the drop hint goes away after dropping on the composer'() {
      await openComposer();
      button('File', composer()).click();
      const zone = await until('the drop area', () => $('.dropzone'));
      const dt = transfer([txt('dropped.txt')]);
      const fire = (name) =>
        zone.dispatchEvent(new DragEvent(name, { dataTransfer: dt, bubbles: true, cancelable: true }));
      fire('dragenter');
      fire('dragover');
      await until('the hint', () => $('.drop-overlay'));
      fire('drop');
      await until('the hint to go', () => !$('.drop-overlay'));
      await until('the file', () => $('.staged-list li'));
      await sleep(100);
      same('files', $$('.staged-list input').map((i) => i.value), ['dropped.txt']);
    },

    async 'deleting the last item of a page goes back a page'(step) {
      if (step === 0) {
        for (let i = 0; i < 51; i++) await add({ type: 'snippet', title: `FILL${i}`, body: 'x', tags: 'fill' });
        location.href = '/?tag=fill&page=2';
        return 'continue';
      }
      if (step === 1) {
        await until('the last page', () => cards().length === 1);
        labelled('Delete item', cards()[0]).click();
        (await until('the question', () => button('Delete'))).click();
        await until('the page before', () => cards().length === 50);
        location.href = '/?tag=fill&page=99';
        return 'continue';
      }
      await until('the first page', () => cards().length === 50);
      same('address', location.search, '?tag=fill');
    },

    async 'text shared while signed out is kept until sign-in'(step) {
      if (step === 0) {
        await fetch('/api/auth/logout', { method: 'POST', headers: H });
        const form = document.createElement('form');
        Object.assign(form, { method: 'POST', action: '/share-target', enctype: 'multipart/form-data' });
        for (const [name, value] of [['title', 'SHARED'], ['text', '</script> & text'], ['url', 'https://example.org/']]) {
          form.append(Object.assign(document.createElement('input'), { type: 'hidden', name, value }));
        }
        document.body.append(form);
        form.submit();
        return 'continue';
      }
      same('address', location.pathname, '/');
      await signInByHand();
      await until('the composer', composer);
      same('text', [$('[aria-label=Title]', composer()).value, text().value], ['SHARED', '</script> & text\nhttps://example.org/']);
      save();
      await until('the save', () => !composer() && card('SHARED'));
      await openComposer();
      same('next entry', [$('[aria-label=Title]', composer()).value, text().value], ['', '']);
    },

    async 'the result of a share is reported'(step) {
      if (step === 0) {
        location.href = '/?share_result=partial';
        return 'continue';
      }
      if (step === 1) {
        await until('the notice', () => $('.notice')?.textContent.includes('5 MB'));
        same('address', location.search, '');
        button('Dismiss').click();
        await until('the notice to go', () => !$('.notice'));
        location.href = '/?share_result=saved';
        return 'continue';
      }
      await until('the confirmation', () => toast() === 'Saved to stash');
      same('notice', Boolean($('.notice')), false);
    },

    async 'shortcuts do nothing behind a dialog'() {
      await add({ type: 'note', title: 'BEHIND', body: 'x' });
      labelled('Delete item', await refreshUntil('BEHIND')).click();
      await until('the question', () => button('Delete'));
      press('n');
      press('/');
      await sleep(100);
      same('composer opened, search focused', [Boolean(composer()), document.activeElement === labelled('Search vault')], [false, false]);
      press('Escape');
      await until('the question to go', () => !button('Delete'));
      await openComposer();
    },

    async 'a large bundle shows a few square images, then all of them'() {
      const canvas = document.createElement('canvas');
      canvas.width = 60;
      canvas.height = 120;
      canvas.getContext('2d').fillRect(0, 0, 60, 120);
      const blob = await new Promise((r) => canvas.toBlob(r, 'image/png'));
      const fd = new FormData();
      fd.set('type', 'bundle');
      fd.set('title', 'GALLERY');
      for (let i = 1; i <= 22; i++) fd.append('files', blob, `photo${i}.png`);
      const res = await fetch('/api/items', { method: 'POST', headers: H, body: fd });
      same('upload', res.ok, true);
      await refreshUntil('GALLERY');
      const images = () => $$('.gallery-item img', card('GALLERY'));
      const squashed = () =>
        $$('.gallery-item', card('GALLERY')).filter((t) => t.clientHeight < t.clientWidth).length;
      same('collapsed: images, squashed', [images().length, squashed()], [6, 0]);
      button('Show all 22 images', card('GALLERY')).click();
      await until('all the images', () => images().length === 22);
      same('expanded: squashed', squashed(), 0);
      button('Show fewer images', card('GALLERY')).click();
      await until('fewer images', () => images().length === 6);
    },

    async 'an image without a thumbnail says so and still opens'() {
      const canvas = document.createElement('canvas');
      canvas.width = canvas.height = 40;
      const blob = await new Promise((r) => canvas.toBlob(r, 'image/webp'));
      same('format', blob.type, 'image/webp');
      await add({ type: 'file', title: 'NOTHUMB', file: new File([blob], 'photo.webp') });
      await refreshUntil('NOTHUMB');
      await until('the message', () => card('NOTHUMB').textContent.includes("Thumbnail can't be generated"));
      labelled('Preview photo.webp', card('NOTHUMB')).click();
      const full = await until('the image', () => $('.lb-stage .img-btn img'));
      await until('the original', () => full.naturalWidth === 40);
    },

    async 'a long note loads in full when expanded, copied, or edited'() {
      allowClipboard();
      const long = '- [ ] first\n' + '- [ ] another line\n'.repeat(500) + '- [ ] the-end';
      await add({ type: 'note', title: 'LONGNOTE', body: long });
      const c = await refreshUntil('LONGNOTE');
      const shows = (t) => card('LONGNOTE').textContent.includes(t);
      same('end in the preview', shows('the-end'), false);
      labelled('Copy to clipboard', c).click();
      await until('the copy', () => copied);
      same('copied all', copied.replaceAll('\r\n', '\n') === long, true); // forms send line ends as CRLF
      button('Show more', c).click();
      await until('the full note', () => shows('the-end'));
      const boxes = () => $$('input[type=checkbox]', card('LONGNOTE'));
      boxes().at(-1).click();
      await until('the tick', () => toast() === 'Checklist updated' && boxes().at(-1).checked && !boxes().at(-1).disabled);
      same('still in full', [boxes().length, shows('the-end')], [502, true]);
      button('Show less', card('LONGNOTE')).click();
      await until('the preview', () => !shows('the-end'));
      labelled('Edit item', card('LONGNOTE')).click();
      const ta = await until('the text', () => $('textarea', editor()));
      same('edits all', ta.value, long.replace('[ ] the-end', '[x] the-end'));
    },

    async 'only used-up share links are called consumed'(step) {
      const views = ['0', '1', '3'];
      const want = [false, true, false];
      if (step > 0) {
        (await until('the share', () => button('Decrypt & Reveal'))).click();
        await until('the text', () => button('Copy to clipboard'));
        const badges = $$('.badge').map((b) => b.textContent);
        same(`${views[step - 1]} views: consumed`, badges.includes('Link consumed'), want[step - 1]);
      }
      if (step === views.length) return;
      const id = await add({ type: 'note', title: 'LINK', body: 'x' });
      const body = new URLSearchParams({ ttl: '1h', max_views: views[step] });
      const share = await (await fetch(`/api/items/${id}/share`, { method: 'POST', headers: H, body })).json();
      location.href = `/s/${share.token}`;
      return 'continue';
    },
  };

  const names = Object.keys(tests);
  const result = (r) => post('result', JSON.stringify(r));

  window.addEventListener('load', async () => {
    const index = Number(sessionStorage.index || 0);
    const step = Number(sessionStorage.step || 0);
    if (index >= names.length) return result({ done: true });
    let error;
    try {
      if (step === 0) {
        if ((await fetch('/api/auth/me')).status === 401) {
          await signIn();
          return location.replace('/');
        }
        await until('the app', () => labelled('Refresh items'));
        await until('the feed', () => !document.body.innerText.includes('Loading'));
      }
      if ((await tests[names[index]](step)) === 'continue') {
        sessionStorage.step = step + 1;
        return;
      }
    } catch (e) {
      error = e.message;
    }
    await rules();
    await result({ name: names[index], error });
    sessionStorage.index = index + 1;
    sessionStorage.step = 0;
    location.replace('/');
  });
})();
