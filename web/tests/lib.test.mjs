// Unit tests for the browser-independent helpers. Run with: npm test
import assert from 'node:assert/strict';
import { afterEach, test } from 'node:test';
import { copyToClipboard } from '../src/lib/format.ts';
import { isTextPaste } from '../src/lib/paste.ts';
import { readSharedText, shareResultMessage } from '../src/lib/shared.ts';
import { applyTheme, getInitialTheme } from '../src/lib/theme.ts';

const realNavigator = Object.getOwnPropertyDescriptor(globalThis, 'navigator');
const realWindow = Object.getOwnPropertyDescriptor(globalThis, 'window');
const realLocalStorage = Object.getOwnPropertyDescriptor(globalThis, 'localStorage');
afterEach(() => {
  Object.defineProperty(globalThis, 'navigator', realNavigator);
  if (realWindow) Object.defineProperty(globalThis, 'window', realWindow);
  else delete globalThis.window;
  if (realLocalStorage) Object.defineProperty(globalThis, 'localStorage', realLocalStorage);
  else delete globalThis.localStorage;
  delete globalThis.document;
});

function fakeBrowser({ writeText, execCommand }) {
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true,
    value: { clipboard: writeText && { writeText } },
  });
  const added = new Set();
  globalThis.document = {
    createElement: () => ({ setAttribute() {}, select() {} }),
    body: { appendChild: (el) => added.add(el), removeChild: (el) => added.delete(el) },
    execCommand,
  };
  return added;
}

test('copyToClipboard reports whether the text was really copied', async () => {
  const refuse = async () => {
    throw new Error('denied');
  };
  fakeBrowser({ writeText: async () => {}, execCommand: () => assert.fail('not needed') });
  assert.equal(await copyToClipboard('x'), true);
  for (const [execCommand, want] of [
    [() => true, true],
    [() => false, false],
    [() => { throw new Error('no'); }, false],
  ]) {
    const left = fakeBrowser({ writeText: refuse, execCommand });
    assert.equal(await copyToClipboard('x'), want);
    assert.equal(left.size, 0, 'the helper element was left on the page');
  }
});

test('isTextPaste keeps text from spreadsheets but still takes copied files', () => {
  const png = { name: 'image.png', type: 'image/png' };
  const pdf = { name: 'my report.pdf', type: 'application/pdf' };
  const photo = { name: 'photo 1.jpg', type: 'image/jpeg' };
  for (const [name, text, files, inField, want] of [
    ['cells copied from a spreadsheet', 'A1\tB1\nA2\tB2', [png], true, true],
    ['the same outside a text field', 'A1\tB1', [png], false, false],
    ['a screenshot', '', [png], true, false],
    ['an image with blank text', ' \n', [png], true, false],
    ['a file with its name', 'photo 1.jpg', [photo], true, false],
    ['a file with its path', '/home/me/photo 1.jpg', [photo], true, false],
    ['a file with its Windows path', 'C:\\Users\\me\\photo 1.jpg', [photo], true, false],
    ['a file with its URI', 'file:///home/me/photo%201.jpg', [photo], true, false],
    ['two files with their names', 'photo 1.jpg\rimage.png', [photo, png], true, false],
    ['a document', 'some text', [pdf], true, false],
    ['text with a stray percent sign', '100%', [png], true, true],
  ]) {
    assert.equal(isTextPaste(text, files, inField), want, name);
  }
});

test('readSharedText prefers the data in the page over the URL', () => {
  const params = new URLSearchParams({ shared_title: ' t ', shared_text: 'a', shared_url: 'b' });
  const page = (textContent) => ({ getElementById: () => (textContent === null ? null : { textContent }) });
  assert.deepEqual(readSharedText(page(null), params), { title: 't', body: 'a\nb', files: false });
  assert.deepEqual(readSharedText(page('{"title":"T","body":"B","files":true}'), params), {
    title: 'T',
    body: 'B',
    files: true,
  });
  assert.equal(readSharedText(page('not json'), params).title, 't');
  assert.deepEqual(readSharedText(page(null), new URLSearchParams()), { title: '', body: '', files: false });
});

test('shareResultMessage only speaks up when something was not saved', () => {
  for (const result of [null, 'saved', 'nonsense']) assert.equal(shareResultMessage(result, 100), '');
  assert.match(shareResultMessage('partial', 25), /Not everything.*25 MB/);
  assert.match(shareResultMessage('too_large', 25), /Nothing was saved.*25 MB/);
  assert.match(shareResultMessage('failed', 25), /could not be saved/);
  assert.match(shareResultMessage('files_lost', 25), /signed out/);
});

test('theme helpers tolerate blocked localStorage without throwing', () => {
  const denied = () => {
    throw new Error('SecurityError');
  };
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: { getItem: denied, setItem: denied },
  });
  Object.defineProperty(globalThis, 'window', {
    configurable: true,
    value: { matchMedia: () => ({ matches: false }) },
  });
  let appliedAttr = '';
  let metaColor = '';
  globalThis.document = {
    documentElement: { setAttribute: (_k, v) => (appliedAttr = v) },
    querySelector: () => ({ setAttribute: (_k, v) => (metaColor = v) }),
  };

  assert.equal(getInitialTheme(), 'dark');
  applyTheme('light');
  assert.equal(appliedAttr, 'light');
  assert.equal(metaColor, '#f6f8fa');
});
