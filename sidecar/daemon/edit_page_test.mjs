// The edit page's script against a fake sidecar: what the page says and
// does for each answer a save, a check and a lost save can get. Run by
// TestEditPageScript (edit_page_test.go) through `node --test`.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';
import { webcrypto as crypto } from 'node:crypto';

const script = readFileSync(new URL('./edit.html', import.meta.url), 'utf8').match(/<script>([\s\S]*)<\/script>/)[1];
// The header the server marks its answers with, from TestEditPageScript, so
// the fake sidecar and the real one cannot drift apart.
const MARK = (process.env.EDIT_MARKER || '').toLowerCase();
if (!MARK) throw new Error('EDIT_MARKER is not set: run this file through go test -run TestEditPageScript');
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

class El {
  constructor(tag) {
    Object.assign(this, { tagName: tag, children: [], textContent: '', hidden: false, disabled: false, readOnly: false,
      value: '', className: '', style: {}, scrollTop: 0, selectionStart: 0, selectionEnd: 0, onclick: null, on: {} });
  }
  addEventListener(type, fn) { (this.on[type] ||= []).push(fn); }
  dispatch(type, extra = {}) { for (const fn of this.on[type] || []) fn({ preventDefault() {}, ...extra }); }
  replaceChildren(...c) { this.children = c; }
  append(...c) { this.children.push(...c); }
  setRangeText() {}
  setSelectionRange() {}
  focus() {}
  click() { if (this.onclick) this.onclick(); this.dispatch('click'); }
  get text() { return this.textContent + this.children.map((c) => (c instanceof El ? c.text : c.textContent)).join(''); }
}

// answer is what the fake sidecar, or something in front of it, sends:
//   { status, body }            the sidecar's JSON, with its header
//   { status, raw, ours: false } a proxy's page or JSON, without the header
//   'network'                    no answer: the connection dropped
//   'hang'                       no answer until the page gives up
function respond(answer, signal) {
  if (answer === 'network') return Promise.reject(new TypeError('Failed to fetch'));
  if (answer === 'hang') {
    return new Promise((_, reject) => signal.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError'))));
  }
  const ours = answer.ours !== false;
  const raw = answer.raw !== undefined ? answer.raw : JSON.stringify(answer.body);
  const after = answer.delay ? sleep(answer.delay) : Promise.resolve();
  return after.then(() => ({
    status: answer.status,
    headers: { get: (n) => (ours && n.toLowerCase() === MARK ? '1' : null) },
    text: async () => raw,
  }));
}

const FILE = { path: '/etc/hoop/config.yaml', name: 'config.yaml', text: 'listeners: []\n', etag: 'e1', version: 'test' };
const VALID = { summary: '1 listener', ran_host: true, tls: [], upstreams: [] };

// page loads the script with a fake DOM. routes maps "METHOD path" to an
// answer, or to a function of the request body that returns one.
async function page(routes) {
  const ids = {};
  const sent = [];
  const document = {
    getElementById: (id) => (ids[id] ||= new El('div')),
    createElement: (tag) => new El(tag),
    createTextNode: (t) => ({ textContent: t }),
  };
  const all = {
    'GET /api/file': { status: 200, body: FILE },
    'POST /api/check': { status: 200, body: VALID },
    ...routes,
  };
  const fetch = (path, opts) => {
    const body = opts.body ? JSON.parse(opts.body) : undefined;
    const key = opts.method + ' ' + path;
    sent.push({ key, body, signal: opts.signal });
    let a = all[key];
    if (typeof a === 'function') a = a(body);
    if (!a) throw new Error('no fake answer for ' + key);
    return respond(a, opts.signal);
  };
  const ctx = vm.createContext({
    document, fetch, console, AbortController, DOMException, Blob, crypto,
    window: { addEventListener() {} },
    history: { replaceState() {} },
    location: { search: '?token=t', host: '127.0.0.1:9094', reload() { ctx.reloaded = true; } },
    URL: { createObjectURL: (blob) => { ctx.downloaded = blob; return 'blob:x'; }, revokeObjectURL() {} },
    // A hundred times faster: the 700 ms check delay is 7 ms, the 30 s
    // save limit 300 ms.
    setTimeout: (fn, ms) => setTimeout(fn, ms / 100),
    clearTimeout,
  });
  vm.runInContext(script, ctx);
  await sleep(30);
  const p = {
    ids, sent, routes: all, ctx,
    title: () => (ids.result.hidden ? '' : ids['result-title'].textContent),
    body: () => ids['result-body'].textContent,
    async download() {
      ids.download.onclick();
      return ctx.downloaded.text();
    },
    puts: () => sent.filter((s) => s.key === 'PUT /api/file'),
    asks: () => sent.filter((s) => s.key === 'POST /api/save-outcome'),
    async edit(more = '# edit\n') {
      ids.text.value += more;
      ids.text.dispatch('input');
      await sleep(40);
    },
    async save() {
      ids.save.click();
      await sleep(40);
    },
  };
  assert.ok(ids.text.value.length > 0, 'the page shows the file');
  return p;
}

const saved = (etag = 'e2') => ({ status: 200, body: { written: true, etag, summary: '1 listener', reload: { outcome: 'applied' } } });
const done = (answer) => ({ status: 200, body: { state: 'done', status: answer.status, answer: answer.body } });
const notReceived = { status: 200, body: { state: 'not_received' } };

test('a save the sidecar answers is reported as it says', async () => {
  const p = await page({ 'PUT /api/file': saved() });
  await p.edit();
  assert.equal(p.ids.save.disabled, false, 'Save is on for a checked edit');
  await p.save();
  assert.match(p.title(), /^Saved \/etc\/hoop\/config\.yaml\. The sidecar applied it\./);
  assert.equal(p.ids.save.disabled, true);
  assert.equal(p.ids.dirty.textContent, 'Saved');
  assert.match(p.puts()[0].body.save_id, /^[0-9a-f]{32}$/);
  assert.equal(p.asks().length, 0);
});

for (const [name, answer] of [
  ['a JSON 502 from a proxy', { status: 502, raw: '{"message":"An invalid response was received from the upstream server"}', ours: false }],
  ['a JSON 504 from a proxy', { status: 504, raw: '{"error":"upstream request timeout"}', ours: false }],
  ['an HTML 502 from a proxy', { status: 502, raw: '<html>502 Bad Gateway</html>', ours: false }],
  ['no answer', 'network'],
]) {
  test(`${name} to a save is no verdict: the page asks, and reports a save that landed as saved`, async () => {
    const p = await page({ 'PUT /api/file': answer, 'POST /api/save-outcome': done(saved()) });
    await p.edit();
    await p.save();
    assert.equal(p.asks().length, 1, 'the page asked what became of the save');
    assert.equal(p.asks()[0].body.save_id, p.puts()[0].body.save_id);
    assert.match(p.title(), /^Saved /);
    assert.equal(p.ids.dirty.textContent, 'Saved');
  });
}

test('a save that never reached the sidecar is reported as not saved, and Save sends it again', async () => {
  const p = await page({ 'PUT /api/file': 'network', 'POST /api/save-outcome': notReceived });
  await p.edit();
  await p.save();
  assert.equal(p.title(), 'Not saved, nothing written. The save never reached the sidecar.');
  assert.equal(p.ids.save.disabled, false);
  p.routes['PUT /api/file'] = saved();
  await p.save();
  assert.match(p.title(), /^Saved /);
  assert.notEqual(p.puts()[1].body.save_id, p.puts()[0].body.save_id, 'a new save has a new id');
});

test('a save the sidecar no longer remembers is reported as unknown, and Save sends it again', async () => {
  const p = await page({ 'PUT /api/file': 'network', 'POST /api/save-outcome': { status: 200, body: { state: 'forgotten' } } });
  await p.edit();
  await p.save();
  assert.match(p.title(), /^The sidecar no longer remembers this save, so this page cannot tell whether the file was written\./);
  assert.doesNotMatch(p.title(), /nothing written/);
  assert.equal(p.ids.save.disabled, false);
  p.routes['PUT /api/file'] = saved();
  await p.save();
  assert.match(p.title(), /^Saved /);
  assert.equal(p.puts()[1].body.etag, p.puts()[0].body.etag, 'the copy carries the etag the page read');
});

test('when the question gets no answer too, Save stays off until Try again settles it', async () => {
  const p = await page({ 'PUT /api/file': 'network', 'POST /api/save-outcome': 'network' });
  await p.edit();
  await p.save();
  assert.match(p.title(), /cannot tell whether the file was written/);
  assert.equal(p.ids.retry.hidden, false);
  assert.equal(p.ids.save.disabled, true);
  await p.edit('# more\n');
  assert.equal(p.ids.save.disabled, true, 'typing does not turn Save on over an open question');
  await p.save();
  assert.equal(p.puts().length, 1, 'no second save while the first is open');
  p.routes['POST /api/save-outcome'] = { status: 502, raw: '{"message":"bad gateway"}', ours: false };
  p.ids.retry.onclick();
  await sleep(40);
  assert.match(p.title(), /cannot tell whether the file was written/, 'a proxy answer to the question settles nothing');
  p.routes['POST /api/save-outcome'] = done(saved());
  p.ids.retry.onclick();
  await sleep(40);
  assert.match(p.title(), /^Saved /);
  assert.equal(p.ids.dirty.textContent, 'Modified', 'the text typed after the save is still to save');
  assert.equal(p.ids.save.disabled, false);
});

test('a save with no answer holds Save off, then asks after the limit', async () => {
  const p = await page({ 'PUT /api/file': 'hang', 'POST /api/save-outcome': done(saved()) });
  await p.edit();
  await p.save();
  assert.equal(p.ids.save.textContent, 'Saving…');
  assert.equal(p.ids.save.disabled, true);
  await p.edit('# more\n');
  assert.equal(p.ids.save.disabled, true, 'typing does not turn Save on during a save');
  await p.save();
  assert.equal(p.puts().length, 1, 'no second save during the first');
  assert.equal(p.asks().length, 0);
  await sleep(400);
  assert.equal(p.asks().length, 1, 'the page asked once the limit passed');
  assert.match(p.title(), /^Saved /);
  assert.equal(p.ids.save.textContent, 'Save and reload');
});

test('the sidecar\'s own refusals are reported as refusals', async () => {
  const p = await page({ 'PUT /api/file': { status: 412, body: { written: false, stale: true, diff: '--- a\n+++ b\n@@ -1 +1 @@\n-x\n+y\n' } } });
  await p.edit();
  await p.save();
  assert.match(p.title(), /^Not saved, nothing written\. The file changed on disk/);
  assert.equal(p.ids.diff.hidden, false);
  assert.deepEqual(p.ids.diff.children.map((c) => c.className), ['', '', 'hunk', 'del', 'add'],
    'the lines that name the files are not marked as removed and added');
  assert.equal(p.asks().length, 0, 'a refusal is a verdict: nothing to ask');

  p.routes['PUT /api/file'] = { status: 409, body: { written: false, error: '/etc/hoop/config.yaml cannot be written: read-only file system', diff: '--- a\n+++ b\n' } };
  await p.save();
  assert.match(p.title(), /cannot be written: read-only file system/);
  assert.equal(p.ids.download.hidden, false, 'the new file is offered as a download');
  assert.equal(p.ids.download.textContent, 'Download config.yaml');
  assert.equal(await p.download(), p.puts()[1].body.text, 'the download holds the text the save sent');

  p.routes['PUT /api/file'] = { status: 412, body: { written: false, stale: true } };
  await p.save();
  assert.match(p.title(), /The file changed on disk/);
  assert.equal(p.ids.diff.hidden, true);
  assert.doesNotMatch(p.body(), /diff/, 'no diff, so the page does not point at one');
});

test('a lost save the sidecar could not write still gets the diff and the download', async () => {
  const refused = { status: 409, body: { written: false, cannot_write: true, error: '/etc/hoop/config.yaml cannot be written: read-only file system', diff: '--- a\n+++ b\n' } };
  const p = await page({ 'PUT /api/file': 'network', 'POST /api/save-outcome': done(refused) });
  await p.edit();
  await p.save();
  assert.equal(p.asks()[0].body.text, p.puts()[0].body.text, 'the question carries the text, so the sidecar can make the diff');
  assert.match(p.title(), /cannot be written: read-only file system/);
  assert.equal(p.ids.diff.hidden, false);
  assert.equal(p.ids.download.hidden, false);

  // An answer with the mark and no diff (the file could not be read) still
  // offers the text.
  delete refused.body.diff;
  p.routes['POST /api/save-outcome'] = done(refused);
  p.routes['PUT /api/file'] = 'network';
  await p.save();
  assert.match(p.title(), /cannot be written/);
  assert.equal(p.ids.diff.hidden, true);
  assert.equal(p.ids.download.hidden, false, 'the download needs no diff');
  await p.edit('# typed after the save\n');
  assert.equal(await p.download(), p.puts()[1].body.text, 'the download holds the text sent, not what was typed after');
});

test('the download holds the text the save sent, even when the person typed while it ran', async () => {
  const p = await page({ 'PUT /api/file': { delay: 120, status: 409, body: { written: false, cannot_write: true, error: 'x cannot be written: read-only file system', diff: '--- a\n+++ b\n' } } });
  await p.edit();
  p.ids.save.click();
  await p.edit('# typed during the save\n');
  await sleep(150);
  assert.match(p.title(), /cannot be written/);
  assert.notEqual(p.ids.text.value, p.puts()[0].body.text);
  assert.equal(await p.download(), p.puts()[0].body.text);
});

test('a save of the text on disk says nothing was written', async () => {
  const p = await page({ 'PUT /api/file': { status: 200, body: { written: false, unchanged: true, etag: 'e2', reload: { outcome: 'unchanged' } } } });
  await p.edit();
  await p.save();
  assert.match(p.title(), /already holds this text, so nothing was written\. The sidecar applied it\./);
  assert.equal(p.ids.dirty.textContent, 'Saved');
});

test('a check answered by a proxy is no verdict on the text', async () => {
  const p = await page({ 'POST /api/check': { status: 502, raw: '{"message":"bad gateway"}', ours: false } });
  await p.edit();
  assert.equal(p.title(), 'The sidecar does not answer.');
  assert.equal(p.ids.save.disabled, true);
  assert.match(p.ids['config-check'].text, /Not checked/);
  p.routes['POST /api/check'] = { status: 200, body: VALID };
  p.ids.retry.onclick();
  await sleep(40);
  assert.equal(p.ids.result.hidden, true);
  assert.equal(p.ids.save.disabled, false);
});

test('an edit stops the check in flight, and its end is no error', async () => {
  const p = await page({});
  p.routes['POST /api/check'] = 'hang';
  const before = p.sent.length;
  await p.edit();
  p.routes['POST /api/check'] = { status: 200, body: VALID };
  await p.edit();
  const checks = p.sent.slice(before).filter((s) => s.key === 'POST /api/check');
  assert.equal(checks.length, 2, 'one check for each edit');
  assert.equal(checks[0].signal.aborted, true, 'the first check is stopped');
  assert.equal(checks[1].signal.aborted, false);
  assert.ok(!p.ids.result || p.ids.result.hidden, 'the stopped check is not reported');
  assert.equal(p.ids.save.disabled, false, 'the newer check counts');
});

test('an older check that answers late does not hide a newer check that failed', async () => {
  const p = await page({});
  let n = 0;
  p.routes['POST /api/check'] = () => (++n === 1 ? { status: 200, body: VALID, delay: 120 } : 'network');
  await p.edit();
  await p.edit();
  assert.equal(p.title(), 'The sidecar does not answer.');
  await sleep(150);
  assert.equal(p.title(), 'The sidecar does not answer.', 'the late answer cleared the failure');
  assert.equal(p.ids.save.disabled, true);
});

test('an upstream the check did not dial is shown as such and does not stop a save', async () => {
  const skipped = { listener: 'own-70', address: 'u70:5432', ok: false, skipped: true, error: 'not dialed: a check dials the first 64 upstream addresses' };
  const p = await page({ 'POST /api/check': { status: 200, body: { ...VALID, upstreams: [skipped] } } });
  await p.edit();
  assert.match(p.ids.host.text, /Not dialed/);
  assert.doesNotMatch(p.ids.host.text, /Unreachable/);
  assert.equal(p.ids.save.disabled, false);
});

test('a token the sidecar refuses ends the page', async () => {
  const p = await page({ 'PUT /api/file': { status: 401, body: { error: 'missing or wrong token' } } });
  await p.edit();
  await p.save();
  assert.equal(p.title(), 'This link is no longer valid.');
  assert.equal(p.ids.save.disabled, true);
  assert.equal(p.ids.save.textContent, 'Save and reload');
  assert.equal(p.ids.text.readOnly, true);
});

test('a file with mixed line ends keeps the end of each line not edited', async () => {
  const mixed = { ...FILE, text: 'a: 1\r\nb: 2\nc: 3\r\nd: 4\r\ne: 5\n' };
  const p = await page({ 'GET /api/file': { status: 200, body: mixed }, 'PUT /api/file': saved() });
  assert.equal(p.ids.dirty.textContent, 'Saved');
  p.ids.text.value = p.ids.text.value.replace('c: 3', 'c: 33');
  await p.edit('f: 6\n');
  await p.save();
  assert.equal(p.puts()[0].body.text, 'a: 1\r\nb: 2\nc: 33\r\nd: 4\r\ne: 5\nf: 6\r\n');
  // The same edit with no change to the last line keeps the file's ends.
  const q = await page({ 'GET /api/file': { status: 200, body: mixed }, 'PUT /api/file': saved() });
  q.ids.text.value = q.ids.text.value.replace('c: 3', 'c: 33');
  await q.edit('');
  await q.save();
  assert.equal(q.puts()[0].body.text, 'a: 1\r\nb: 2\nc: 33\r\nd: 4\r\ne: 5\n');
});

test('a line copied between two edits does not move the line ends of the lines it copies', async () => {
  // Most lines end with CRLF, so new lines do; the LF lines keep LF.
  const mixed = { ...FILE, text: 'a: 1\r\nx: 0\r\nk: v\nm: n\n\nz: 9\r\nq: 1\r\n' };
  const p = await page({ 'GET /api/file': { status: 200, body: mixed }, 'PUT /api/file': saved() });
  p.ids.text.value = p.ids.text.value.replace('a: 1\n', 'a: 11\nm: n\n\n').replace('z: 9', 'z: 99');
  await p.edit('');
  await p.save();
  assert.equal(p.puts()[0].body.text, 'a: 11\r\nm: n\r\n\r\nx: 0\r\nk: v\nm: n\n\nz: 99\r\nq: 1\r\n');
});

// lcs is the length of a longest common subsequence, by the textbook table.
function lcs(a, b) {
  const t = Array.from({ length: a.length + 1 }, () => new Array(b.length + 1).fill(0));
  for (let i = a.length - 1; i >= 0; i--) {
    for (let j = b.length - 1; j >= 0; j--) t[i][j] = a[i] === b[j] ? t[i + 1][j + 1] + 1 : Math.max(t[i + 1][j], t[i][j + 1]);
  }
  return t[0][0];
}

test('the line diff keeps a longest run of lines, and gives up past its limit', async () => {
  const { ctx } = await page({});
  // xorshift32: integer steps only, so every value is drawn.
  let seed = 7;
  const drawn = new Set();
  const rand = (n) => {
    seed ^= seed << 13;
    seed ^= seed >>> 17;
    seed ^= seed << 5;
    return (seed >>> 0) % n;
  };
  for (let t = 0; t < 2000; t++) {
    const a = Array.from({ length: 1 + rand(12) }, () => 'l' + rand(4));
    const b = [];
    for (const l of a) {
      if (rand(5) === 0) continue;
      if (rand(6) === 0) b.push('n' + rand(4));
      b.push(l);
      if (rand(7) === 0) b.push('l' + rand(4));
    }
    for (const l of a.concat(b)) drawn.add(l);
    const kept = ctx.keptLines(a, b, a.length + b.length);
    let last = -1, count = 0;
    kept.forEach((j, i) => {
      if (j < 0) return;
      assert.ok(j > last && a[j] === b[i], `a kept line out of order or changed: ${a} / ${b}`);
      last = j;
      count++;
    });
    assert.equal(count, lcs(a, b), `not a longest run: ${a} / ${b}`);
    const d = a.length + b.length - 2 * count;
    if (d > 0) assert.equal(ctx.keptLines(a, b, d - 1), null, 'it did not give up below the distance');
  }
  assert.equal(drawn.size, 8, `the cases drew only ${[...drawn]}`);
});

test('a text too changed to diff in time keeps line ends by an in-order match', async () => {
  // 3000 lines, a third with LF; 1495 of them edited, and a copy of line
  // 2982 put after line 0. The diff would take too long, so the page
  // matches lines in order: the copy takes line 2982 and its LF, and the
  // lines it skips take the file's usual CRLF.
  const lines = Array.from({ length: 3000 }, (_, i) => 'k' + i + ': v');
  const text = lines.map((l, i) => l + (i % 3 ? '\r\n' : '\n')).join('');
  const p = await page({ 'GET /api/file': { status: 200, body: { ...FILE, text } }, 'PUT /api/file': saved() });
  const edited = lines.map((l, i) => (i % 2 && i < 2990 ? 'k' + i + ': w' : l));
  edited.splice(1, 0, 'k2982: v');
  p.ids.text.value = edited.join('\n') + '\n';
  await p.edit('');
  await p.save();
  const sent = p.puts()[0].body.text;
  assert.ok(sent.startsWith('k0: v\nk2982: v\nk1: w\r\nk2: v\r\n'), sent.slice(0, 60));
  assert.ok(sent.includes('\nk6: v\r\n'), 'a line the match skipped keeps the usual end');
  assert.ok(sent.endsWith('k2997: v\nk2998: v\r\nk2999: v\r\n'), 'the lines after the last edit keep their own');
});

test('a CRLF file keeps its line ends in a save', async () => {
  const crlf = { ...FILE, text: 'a: 1\r\nb: 2\r\n' };
  const p = await page({ 'GET /api/file': { status: 200, body: crlf }, 'PUT /api/file': saved() });
  assert.equal(p.ids.dirty.textContent, 'Saved', 'a CRLF file is not modified on open');
  await p.edit('c: 3\n');
  await p.save();
  assert.equal(p.puts()[0].body.text, 'a: 1\r\nb: 2\r\nc: 3\r\n');
});
