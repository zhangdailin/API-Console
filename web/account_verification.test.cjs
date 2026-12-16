const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('./test-support.cjs');

function harness({ challenge, getError } = {}) {
  const calls = [];
  const toasts = [];
  const posted = [];
  const listeners = [];
  const frameWindow = { postMessage: (data, origin) => posted.push({ data, origin }) };
  const frame = { contentWindow: frameWindow, src: '', removeAttribute(name) { delete this[name]; } };
  const status = { textContent: '', dataset: {} };
  const modals = [];
  const context = vm.createContext({
    window: {
      addEventListener: (type, fn) => listeners.push(fn),
      removeEventListener: (type, fn) => { const i = listeners.indexOf(fn); if (i >= 0) listeners.splice(i, 1); },
    },
    URL, AbortController, setTimeout, clearTimeout,
    fetch: async (url, opts) => {
      calls.push([url, 'SDK', opts.credentials, opts.integrity]);
      return { ok: true, arrayBuffer: async () => new ArrayBuffer(8) };
    },
    document: { currentScript: { src: 'https://gateway.invalid/private/js/account-verification.js?v=1' },
      getElementById: (id) => ({ verificationFrame: frame, verificationStatus: status })[id] || null },
    ConsoleUI: { modal: (id, open) => modals.push([id, open]) },
    ConsoleAPI: {
      jsonOptions: (method, value) => ({ method, body: JSON.stringify(value) }),
      json: async (url, options) => {
        calls.push(options ? [url, options.method, JSON.parse(options.body)] : [url, 'GET']);
        if (!options && getError) throw new Error(getError);
        return options ? {} : challenge;
      },
    },
    showToast: (text, tone) => toasts.push([text, tone]),
    loadAccounts: () => calls.push(['reload']),
  });
  context.globalThis = context;
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'static/js/account-verification.js'), 'utf8'), context);
  const dispatch = (source, data) => listeners.slice().forEach(fn => fn({ source, data }));
  return { api: context.AccountVerification, calls, toasts, posted, frame, frameWindow, status, modals, dispatch, listeners };
}

const challenge = { version: 'fixture-version', sdk: 'bytedance_captcha', params: { info: { did: '75', fp: 'verify_x' }, verify_data: '{"type":"verify"}' } };

test('the captcha SDK runs only in a sandboxed frame without same-origin access', () => {
  const html = fs.readFileSync(path.join(__dirname, 'templates/pages/accounts.html'), 'utf8');
  const frameTag = html.match(/<iframe[^>]*id="verificationFrame"[^>]*>/)[0];
  assert.match(frameTag, /sandbox="allow-scripts"/);
  assert.doesNotMatch(frameTag, /allow-same-origin/);
  const doc = fs.readFileSync(path.join(__dirname, 'static/js/doubao-verification.html'), 'utf8');
  assert.match(doc, /URL.createObjectURL/);
  assert.match(doc, /rmc-captcha\/1\.0\.0\.739\/captcha\.js/);
  assert.match(doc, /event\.source !== parent/);
});

test('an upstream error is not a displayed or completed challenge', async () => {
  const h = harness({ challenge });
  await h.api.open(505);
  h.dispatch(h.frameWindow, { source: 'doubao-verify', type: 'loading' });
  assert.match(h.status.textContent, /获取验证题目/);
  h.dispatch(h.frameWindow, { source: 'doubao-verify', type: 'error', detail: '参数错误[5005][501]' });
  assert.match(h.status.textContent, /参数错误\[5005\]\[501\]/);
  await h.api.reload();
  assert.deepEqual(h.calls.map(c => c[1]), ['GET', 'SDK', 'GET', 'SDK']);
  assert.equal(h.listeners.length, 1);
  h.api.close();
});

test('the challenge reaches only the frame and an answer lifts the park', async () => {
  const h = harness({ challenge });
  await h.api.open(7);
  assert.deepEqual(h.calls[0], ['/api/accounts/7/verification', 'GET']);
  assert.equal(h.frame.src, 'https://gateway.invalid/private/js/doubao-verification.html?v=1');
  assert.equal(h.frame.srcdoc, undefined);
  // Messages from any other window are ignored.
  h.dispatch({}, { source: 'doubao-verify', type: 'ready' });
  h.dispatch({}, { source: 'doubao-verify', type: 'success' });
  assert.equal(h.posted.length, 0);
  assert.equal(h.calls.length, 2);
  assert.equal(h.calls[1][0], 'https://gateway.invalid/private/js/doubao/1.0.0.739/captcha.js');
  assert.equal(h.calls[1][2], 'omit');
  assert.match(h.calls[1][3], /^sha256-/);
  h.dispatch(h.frameWindow, { source: 'doubao-verify', type: 'ready' });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(h.posted.length, 1);
  assert.equal(h.posted[0].data.sdk.byteLength, 8);
  assert.deepEqual(JSON.parse(JSON.stringify(h.posted[0].data.params)), challenge.params);
  h.dispatch(h.frameWindow, { source: 'doubao-verify', type: 'success' });
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(h.calls[2], ['/api/accounts/7/verification', 'POST', { version: challenge.version }]);
  assert.deepEqual(h.calls[3], ['reload']);
  assert.equal(h.toasts.at(-1)[1], 'success');
  assert.equal(h.listeners.length, 0, 'the message listener outlived the dialog');
});

test('an account without a recorded challenge says what to do', async () => {
  const h = harness({ getError: 'no recent verification challenge is recorded for this account' });
  await h.api.open(7);
  assert.match(h.toasts[0][0], /先让它处理一次请求/);
  assert.equal(h.frame.src, '');
});
