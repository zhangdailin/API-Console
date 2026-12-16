// Doubao human verification.
//
// The upstream parks an account behind a captcha only a person can answer. The
// console answers it with the upstream's own captcha SDK, handed the recorded
// challenge and the device identity the refused request presented.
//
// The SDK is third-party script, so it never runs in the console's origin:
// it lives in a sandboxed verification frame (allow-scripts only), whose origin is
// opaque. It cannot read the console's cookies or storage, nor call its API
// with the admin session. The frame and this page talk only by postMessage,
// and each side checks the other's window.
(() => {
  const scriptURL = new URL(document.currentScript.src);
  const mirror = new URL('doubao/1.0.0.739/captcha.js', scriptURL).href;
  const integrity = 'sha256-IocK0F2fXE18vwj839l5gv+UPH4Z7IxtXLgrb5W3fzI=';
  // srcdoc inherits the admin page's restrictive script policy. This frame
  // has its own response policy and still has no access to the admin origin.
  const frameURL = new URL('doubao-verification.html', scriptURL);
  frameURL.search = scriptURL.search;

  // Fetch public bytes without admin credentials. An opaque iframe cannot
  // directly fetch a private-network origin in some browsers.
  async function readMirror(signal) {
    try {
      const response = await fetch(mirror, { credentials: 'omit', integrity, redirect: 'error', signal });
      if (response.ok) return await response.arrayBuffer();
    } catch (_) { /* Try the official CDN URLs inside the isolated frame. */ }
    return null;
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
      clearTimeout(active.readyTimeout);
    }
    active = null;
    const frame = document.getElementById('verificationFrame');
    if (frame) frame.removeAttribute('src');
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
          clearTimeout(active.readyTimeout);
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
    const readyTimeout = setTimeout(() => {
      if (active?.listener === listener && !active.sent) setStatus('验证页面未能打开，请重新加载或前往豆包官网验证。', 'error');
    }, 15000);
    active = { id, listener, controller, timeout, readyTimeout };
    window.addEventListener('message', listener);
    setStatus('正在加载豆包官方验证组件…', 'info');
    ConsoleUI.modal('verificationModal', true);
    frame.src = frameURL.href;
  }

  globalThis.AccountVerification = { open, close, reload: () => active && open(active.id) };
})();
