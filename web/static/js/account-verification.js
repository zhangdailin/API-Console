// Doubao human verification.
//
// The upstream parks an account behind a captcha only a person can answer. The
// console answers it with the upstream's own captcha SDK, handed the recorded
// challenge and the device identity the refused request presented.
//
// The SDK is third-party script, so it never runs in the console's origin:
// it lives in a sandboxed srcdoc frame (allow-scripts only), whose origin is
// opaque. It cannot read the console's cookies or storage, nor call its API
// with the admin session. The frame and this page talk only by postMessage,
// and each side checks the other's window.
(() => {
  const scriptURL = document.currentScript?.src;
  const mirror = scriptURL && new URL('doubao/1.0.0.739/captcha.js', scriptURL).href;
  const integrity = 'sha256-IocK0F2fXE18vwj839l5gv+UPH4Z7IxtXLgrb5W3fzI=';
  const SDK_SOURCES = [
    'https://lf-rc1.yhgfb-cn-static.com/obj/rc-verifycenter/rmc-captcha/1.0.0.739/captcha.js',
    'https://lf-rc2.yhgfb-cn-static.com/obj/rc-verifycenter/rmc-captcha/1.0.0.739/captcha.js',
    'https://lf-cdn-tos.bytescm.com/obj/rc-verifycenter/rmc-captcha/1.0.0.739/captcha.js',
  ];

  // Fetch public bytes without admin credentials. An opaque iframe cannot
  // directly fetch a private-network origin in some browsers.
  async function readMirror(signal) {
    if (!mirror) return null;
    try {
      const response = await fetch(mirror, { credentials: 'omit', integrity, redirect: 'error', signal });
      if (response.ok) return await response.arrayBuffer();
    } catch (_) { /* Try the official CDN URLs inside the isolated frame. */ }
    return null;
  }

  // frameDocument is the sandboxed page. It loads the SDK once it receives the
  // challenge and reports only what happened, never the SDK's result payload.
  function frameDocument() {
    return `<!doctype html><meta charset="utf-8">
<style>html,body{margin:0;background:transparent;font:14px system-ui,sans-serif}#c{min-height:380px;display:flex;justify-content:center}</style>
<div id="c"></div>
<script>
(function () {
  var sources = ${JSON.stringify(SDK_SOURCES)};
  var started = false;
  function send(type, detail) { parent.postMessage({ source: 'doubao-verify', type: type, detail: detail || '' }, '*'); }
  function load(index, done) {
    if (index >= sources.length) { send('error', '无法下载官方验证组件，请稍后重试，或打开豆包官网完成验证。'); return; }
    var script = document.createElement('script');
    script.src = sources[index];
    if (!script.src.startsWith('blob:')) {
      script.crossOrigin = 'anonymous';
      script.integrity = ${JSON.stringify(integrity)};
    }
    var timer = setTimeout(next, 6000);
    function next() {
      clearTimeout(timer);
      script.onload = script.onerror = null;
      script.remove();
      load(index + 1, done);
    }
    script.onerror = next;
    script.onload = function () {
      clearTimeout(timer);
      if (!window.bdCaptcha || typeof window.bdCaptcha.CaptchaVerify !== 'function') { next(); return; }
      done();
    };
    document.head.appendChild(script);
  }
  function observeChallenge() {
    var root = document.getElementById('c');
    var state = '';
    var deadline = Date.now() + 18000;
    function inspect() {
      var text = root.innerText || '';
      var failure = text.match(/参数错误|验证已过期|网络环境较差|加载失败|网络异常|请求失败|验证失效/);
      var image = Array.from(root.querySelectorAll('img')).some(function (img) {
        return img.complete && img.naturalWidth >= 50 && img.naturalHeight >= 40 && img.getClientRects().length;
      });
      var next = failure ? 'error' : image ? 'rendered' : Date.now() >= deadline ? 'timeout' : 'waiting';
      if (next === state) return;
      state = next;
      if (failure) {
        var codes = text.match(/\\[[0-9]{3,5}\\]/g) || [];
        send('error', '豆包提示：' + failure[0] + codes.slice(0, 2).join('') + '。可在组件内刷新；仍失败请前往豆包官网验证。');
      } else if (next === 'rendered') send('rendered');
      else if (next === 'timeout') send('error', '未能确认题面已加载。若未显示题目，请重新加载或前往豆包官网验证。');
      else send('loading');
    }
    root.addEventListener('load', inspect, true);
    new MutationObserver(inspect).observe(root, {childList: true, subtree: true, characterData: true, attributes: true});
    setTimeout(inspect, 18100);
    inspect();
  }
  function start(params) {
    load(0, async function () {
      try {
        var instance = new window.bdCaptcha.CaptchaVerify({
          info: params.info, ele: 'c', host: params.host, env: params.env,
          successCb: function () { send('success'); },
          closeCb: function () { send('closed'); },
          feedbackSubmitCb: function () {}
        });
        observeChallenge();
        await instance.init();
        await instance.render(params.verify_data);
      } catch (_) { send('error', '官方组件未能初始化，请重新加载或前往豆包官网验证。'); }
    });
  }
  window.addEventListener('message', function (event) {
    if (event.source !== parent || started || !event.data || event.data.source !== 'doubao-verify-host') return;
    started = true;
    if (event.data.sdk instanceof ArrayBuffer) {
      sources.unshift(URL.createObjectURL(new Blob([event.data.sdk], { type: 'application/javascript' })));
    }
    start(event.data.params || {});
  });
  send('ready');
})();
<\/script>`;
  }

  let active = null;

  function setStatus(text, tone) {
    const node = document.getElementById('verificationStatus');
    if (!node) return;
    node.textContent = text;
    node.dataset.tone = tone || '';
  }

  function close() {
    if (active) {
      window.removeEventListener('message', active.listener);
      active.controller.abort();
      clearTimeout(active.timeout);
    }
    active = null;
    const frame = document.getElementById('verificationFrame');
    if (frame) frame.removeAttribute('srcdoc');
    ConsoleUI.modal('verificationModal', false);
  }

  async function solved(id, version) {
    setStatus('验证已完成，正在恢复账号调度…', 'info');
    try {
      await ConsoleAPI.json(`/api/accounts/${id}/verification`, ConsoleAPI.jsonOptions('POST', { version }));
      close();
      showToast('验证已完成，账号已恢复调度；下一次请求会确认上游是否放行', 'success');
      if (typeof loadAccounts === 'function') loadAccounts();
    } catch (err) {
      setStatus('验证已完成，但恢复账号失败：' + (err && err.message || err), 'error');
    }
  }

  async function open(id) {
    let challenge;
    try {
      challenge = await ConsoleAPI.json(`/api/accounts/${id}/verification`);
    } catch (err) {
      showToast(String(err && err.message || err).includes('no recent verification')
        ? '没有该账号最近的验证记录：先让它处理一次请求，再点验证'
        : '获取验证信息失败', 'error');
      return;
    }
    if (!challenge || challenge.sdk !== 'bytedance_captcha' || !challenge.params || !challenge.version) {
      showToast('该账号的验证类型暂不支持', 'error');
      return;
    }
    close();
    const frame = document.getElementById('verificationFrame');
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), 13000);
    const sdk = readMirror(controller.signal).finally(() => clearTimeout(timeout));
    const listener = (event) => {
      if (!active || event.source !== frame.contentWindow || !event.data || event.data.source !== 'doubao-verify') return;
      switch (event.data.type) {
        case 'ready':
          if (active.sent) return;
          active.sent = true;
          sdk.then(bytes => {
            if (active?.listener !== listener) return;
            frame.contentWindow.postMessage({ source: 'doubao-verify-host', params: challenge.params, sdk: bytes }, '*', bytes ? [bytes] : []);
          });
          break;
        case 'loading':
          setStatus('官方组件已加载，正在获取验证题目…', 'info');
          break;
        case 'rendered':
          setStatus('请完成下方的豆包官方验证', '');
          break;
        case 'success':
          solved(id, challenge.version);
          break;
        case 'closed':
          setStatus('验证已关闭，可重新打开再试', 'warn');
          break;
        case 'error':
          setStatus('验证组件出错：' + event.data.detail, 'error');
          break;
      }
    };
    active = { id, listener, controller, timeout };
    window.addEventListener('message', listener);
    setStatus('正在加载豆包官方验证组件…', 'info');
    ConsoleUI.modal('verificationModal', true);
    frame.srcdoc = frameDocument();
  }

  globalThis.AccountVerification = { open, close, frameDocument, reload: () => active && open(active.id) };
})();
