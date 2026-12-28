// Runs the tests in page.js in a real browser against a throwaway server. Run with: npm run test:ui
//
// It needs Go and Chrome or Chromium; set CHROME if the browser is not found. Nothing is installed. The
// browser talks to a small proxy that adds page.js to the app and can delay or fail chosen requests, so
// the app itself needs no test hooks.
import { spawn, spawnSync } from 'node:child_process';
import { existsSync, mkdtempSync, readFileSync, rmSync } from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { DatabaseSync } from 'node:sqlite';

const TIME_LIMIT_MS = 120_000;
const here = import.meta.dirname;
const repo = path.resolve(here, '../../..');

const chrome = [
  process.env.CHROME,
  '/usr/bin/google-chrome',
  '/usr/bin/chromium',
  '/usr/bin/chromium-browser',
  '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
  'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe',
  '/mnt/c/Program Files/Google/Chrome/Application/chrome.exe', // Windows Chrome from WSL
].find((p) => p && existsSync(p));
if (!chrome) {
  console.error('Chrome was not found. Set CHROME to the path of a Chrome or Chromium binary.');
  process.exit(2);
}
const viaWSL = chrome.startsWith('/mnt/');

const dir = mkdtempSync(path.join(tmpdir(), 'stash-ui-'));
const powershell = (script) =>
  spawnSync('/mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe', ['-NoProfile', '-Command', script], {
    cwd: '/mnt/c',
    encoding: 'utf8',
  }).stdout.trim();
// Windows Chrome cannot use a profile on the Linux side.
const profile = viaWSL ? `${powershell('$env:TEMP')}\\${path.basename(dir)}` : path.join(dir, 'profile');

let server;
let browser;
function cleanUp() {
  browser?.kill();
  server?.kill();
  if (viaWSL) {
    // Ending the WSL side leaves Chrome running, so end the processes that use this run's profile.
    powershell(
      `$p = '${profile}'; Get-CimInstance Win32_Process | Where-Object { $_.Name -eq 'chrome.exe' -and $_.CommandLine -like "*$p*" } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }; Start-Sleep 1; Remove-Item -Recurse -Force $p -ErrorAction SilentlyContinue`
    );
  }
  rmSync(dir, { recursive: true, force: true, maxRetries: 5, retryDelay: 200 });
}
function finish(code) {
  cleanUp();
  process.exit(code);
}
process.on('SIGINT', () => finish(130));

const listen = (srv) =>
  new Promise((resolve) => srv.listen(0, '127.0.0.1', () => resolve(srv.address().port)));
async function freePort() {
  const probe = net.createServer();
  const port = await listen(probe);
  await new Promise((resolve) => probe.close(resolve));
  return port;
}

const binary = path.join(dir, process.platform === 'win32' ? 'stash.exe' : 'stash');
const build = spawnSync('go', ['build', '-o', binary, '.'], { cwd: repo, stdio: 'inherit' });
if (build.status !== 0) finish(1);

const appPort = await freePort();
const data = path.join(dir, 'data');
server = spawn(binary, [], {
  stdio: ['ignore', 'ignore', 'pipe'],
  env: {
    ...process.env,
    STASH_ADDR: `127.0.0.1:${appPort}`,
    STASH_DATA: data,
    STASH_SECRET: 'browser-test-secret-0123456789abcdef',
    STASH_USER: 'admin',
    STASH_PASSWORD: 'ui-test',
    STASH_PASSWORD_HASH: '',
    STASH_MAX_UPLOAD_MB: '5',
    STASH_TRUSTED_PROXY: '',
  },
});
let serverLog = '';
server.stderr.on('data', (d) => (serverLog += d));

let rules = []; // [{ method, url, delay, status, skip, once }]
let results = 0;
let failures = 0;

const control = {
  '/__test/page.js': (_, res) => {
    res.setHeader('Content-Type', 'text/javascript');
    res.end(readFileSync(path.join(here, 'page.js')));
  },
  '/__test/rules': (body, res) => {
    rules = JSON.parse(body);
    res.end();
  },
  '/__test/damage': (body, res) => {
    const db = new DatabaseSync(path.join(data, 'stash.db'));
    db.prepare('UPDATE items SET body_enc = zeroblob(60) WHERE id = ?').run(Number(body));
    db.close();
    res.end();
  },
  '/__test/result': (body, res) => {
    res.end();
    const { name, error, done } = JSON.parse(body);
    if (done) {
      console.log(`${results - failures} of ${results} browser tests passed`);
      finish(failures || !results ? 1 : 0);
    }
    results++;
    if (error) failures++;
    console.log(error ? `not ok  ${name}\n        ${error}` : `ok      ${name}`);
  },
};

const proxy = http.createServer((req, res) => {
  const chunks = [];
  req.on('data', (c) => chunks.push(c));
  req.on('end', async () => {
    const body = Buffer.concat(chunks);
    if (control[req.url]) return control[req.url](body, res);

    const i = rules.findIndex(
      (r) => req.method === r.method && new RegExp(r.url).test(req.url) && !(r.skip-- > 0)
    );
    const rule = rules[i];
    if (rule?.once) rules.splice(i, 1);
    if (rule?.delay) await new Promise((r) => setTimeout(r, rule.delay));
    if (rule?.status) {
      res.writeHead(rule.status, { 'Content-Type': 'application/json' });
      return res.end('{"error":"simulated failure"}');
    }

    const upstream = http.request(
      { host: '127.0.0.1', port: appPort, method: req.method, path: req.url, headers: req.headers },
      (from) => {
        const isPage = (from.headers['content-type'] || '').startsWith('text/html');
        if (!isPage || req.url.startsWith('/api')) {
          res.writeHead(from.statusCode, from.headers);
          return from.pipe(res);
        }
        const html = [];
        from.on('data', (c) => html.push(c));
        from.on('end', () => {
          const { 'content-length': _, ...headers } = from.headers;
          res.writeHead(from.statusCode, headers);
          res.end(Buffer.concat(html).toString().replace('<head>', '<head><script src="/__test/page.js"></script>'));
        });
      }
    );
    upstream.on('error', () => res.destroy());
    upstream.end(body);
  });
});

for (let i = 0; !serverLog.includes('listening on'); i++) {
  if (i > 100 || server.exitCode !== null) {
    console.error(`The server did not start:\n${serverLog}`);
    finish(1);
  }
  await new Promise((r) => setTimeout(r, 50));
}
const url = `http://localhost:${await listen(proxy)}/`;
browser = spawn(
  chrome,
  ['--headless=new', '--disable-gpu', '--no-first-run', '--window-size=1280,900', `--user-data-dir=${profile}`, url],
  { stdio: 'ignore', cwd: viaWSL ? '/mnt/c' : undefined }
);
setTimeout(() => {
  console.error(`Gave up after ${TIME_LIMIT_MS / 1000}s with ${results} results.\n${serverLog}`);
  finish(1);
}, TIME_LIMIT_MS);
