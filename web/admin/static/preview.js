// Preview of the title's playing recording (S5, ADR-004). The server hands
// out a signed link prefix for one session; every stream request goes
// through a networking plugin that puts the current prefix in front of the
// file, renews the link at half its lifetime and, when nginx answers 410
// (expired: the tab slept, the clock jumped), renews once and sends again.
(() => {
  'use strict';

  const defaultClock = { mono: () => performance.now(), wall: () => Date.now() };
  // Tests replace window.vodStreamClock; read it on every use.
  const clock = () => window.vodStreamClock || defaultClock;

  // rewrite puts base in front of the file part of an own /stream/ URL;
  // any other URL is returned as it is.
  function rewrite(uri, base, origin) {
    let u;
    try { u = new URL(uri); } catch (e) { return uri; }
    if (u.origin !== origin || !u.pathname.startsWith('/stream/')) return uri;
    const p = u.pathname.split('/'); // ['', 'stream', exp, sig, sid, asset, dir, ...file]
    if (p.length < 8) return uri;
    u.pathname = base + p.slice(7).join('/');
    return u.toString();
  }
  window.vodStream = { rewrite };

  const isOwnStream = (uri) => rewrite(uri, '/x/', location.origin) !== uri;

  let cur = null;      // {sid, base, ttlMs, gotMono, gotWall}
  let renewing = null; // one renewal shared by every request waiting for it

  function set(g) {
    cur = { sid: g.sid, base: g.base, ttlMs: g.ttl_s * 1000, gotMono: clock().mono(), gotWall: clock().wall() };
    return g;
  }

  function stale() {
    const half = cur.ttlMs / 2;
    return clock().mono() - cur.gotMono > half || clock().wall() - cur.gotWall > half;
  }

  // The class of a failed start or renewal, for the message.
  function failureClass(status) {
    switch (status) {
      case 401: return 'auth';
      case 403: return 'forbidden';
      case 404: return 'gone';
      case 429: return 'limit';
      default: return 'network';
    }
  }

  class RequestFailed extends Error {
    constructor(cls) { super(cls); this.cls = cls; }
  }

  async function post(url) {
    let r;
    try {
      r = await fetch(url, { method: 'POST', credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'application/json' } });
    } catch (e) {
      throw new RequestFailed('network');
    }
    if (!r.ok) throw new RequestFailed(failureClass(r.status));
    return r.json();
  }

  function renewalError(cls) {
    const E = shaka.util.Error;
    return new E(E.Severity.CRITICAL, E.Category.NETWORK, E.Code.HTTP_ERROR, { vodRenewal: cls });
  }

  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

  // A network error or 5xx (serve restarting, a dropped connection) is tried
  // again after 1, 2 and 4 s; refusals (auth, forbidden, gone, limit) are final.
  async function renewWithRetry(sid) {
    for (let delay = 1000; ; delay *= 2) {
      try {
        return await post(`/admin/stream-sessions/${encodeURIComponent(sid)}/renew`);
      } catch (e) {
        const cls = e instanceof RequestFailed ? e.cls : 'network';
        if (cls !== 'network' || delay > 4000) throw renewalError(cls);
        await sleep(delay);
      }
    }
  }

  function renew() {
    renewing ??= renewWithRetry(cur.sid)
      .then(set)
      .finally(() => { renewing = null; });
    return renewing;
  }

  const isNetworkRenewal = (e) => e && e.data && e.data[0] && e.data[0].vodRenewal === 'network';

  const httpStatus = (e) => (e && e.code === shaka.util.Error.Code.BAD_HTTP_STATUS ? e.data[1] : 0);

  function plugin(uri, request, type, progress, headers, config) {
    const stream = cur !== null && isOwnStream(uri);
    let inner = null;
    let aborted = false;
    const fetchOp = (u) => {
      if (aborted) throw new shaka.util.Error(shaka.util.Error.Severity.RECOVERABLE, shaka.util.Error.Category.PLAYER, shaka.util.Error.Code.OPERATION_ABORTED);
      inner = shaka.net.HttpFetchPlugin.parse(u, request, type, progress, headers, config);
      return inner.promise;
    };
    const op = async () => {
      if (!stream) return fetchOp(uri);
      if (stale()) {
        // Early renewal: the current link still works, so a network failure is
        // not the end; the 410 path renews again once it really expires.
        try { await renew(); } catch (e) { if (!isNetworkRenewal(e)) throw e; }
      }
      const sent = cur.base;
      try {
        return await fetchOp(rewrite(uri, cur.base, location.origin));
      } catch (e) {
        if (httpStatus(e) !== 410) throw e;
        // Another request may have renewed already; otherwise renew (shared by
        // every 410 of this moment).
        if (cur.base === sent) await renew();
        return fetchOp(rewrite(uri, cur.base, location.origin));
      }
    };
    return new shaka.util.AbortableOperation(op(), () => {
      aborted = true;
      return inner ? inner.abort() : Promise.resolve();
    });
  }

  function register() {
    const NE = shaka.net.NetworkingEngine;
    for (const scheme of ['http', 'https']) NE.registerScheme(scheme, plugin, NE.PluginPriority.APPLICATION);
  }

  function setup(root) {
    const open = root.querySelector('.preview-open');
    const close = root.querySelector('.preview-close');
    const box = root.querySelector('.preview-player');
    const video = root.querySelector('.preview-video');
    const msg = root.querySelector('.preview-msg');
    let player = null;
    let ui = null;

    const say = (key) => {
      msg.textContent = root.dataset['msg' + key.charAt(0).toUpperCase() + key.slice(1)] || '';
      msg.hidden = false;
    };

    async function stop() {
      const p = player, u = ui;
      player = ui = null;
      cur = null;
      box.hidden = true;
      open.hidden = false;
      if (u) await u.destroy(); else if (p) await p.destroy();
    }

    function onError(e) {
      const err = e.detail;
      if (!err || err.severity !== shaka.util.Error.Severity.CRITICAL) return;
      const renewal = err.data && err.data[0] && err.data[0].vodRenewal;
      if (renewal) say(renewal);
      else if (httpStatus(err) === 403 && isOwnStream(String(err.data[0]))) say('refresh');
      else say('network');
      stop();
    }

    open.addEventListener('click', async () => {
      msg.hidden = true;
      if (!window.MediaSource && !window.ManagedMediaSource) { say('unsupported'); return; }
      open.disabled = true;
      let g;
      try {
        g = set(await post(`/admin/titles/${encodeURIComponent(open.dataset.title)}/recording/stream`));
      } catch (e) {
        open.disabled = false;
        say(e instanceof RequestFailed ? e.cls : 'network');
        return;
      }
      open.disabled = false;
      open.hidden = true;
      box.hidden = false;
      player = new shaka.Player();
      player.configure({ streaming: { preferNativeHls: false } });
      player.addEventListener('error', onError);
      await player.attach(video);
      ui = new shaka.ui.Overlay(player, root.querySelector('.preview-box'), video);
      try {
        await player.load(new URL(g.base + g.dash, location.origin).href);
      } catch (e) {
        const renewal = e && e.data && e.data[0] && e.data[0].vodRenewal;
        say(renewal || (e && e.code === shaka.util.Error.Code.LOAD_INTERRUPTED ? 'network' : 'unavailable'));
        await stop();
        return;
      }
      if (player.getLoadMode() !== shaka.Player.LoadMode.MEDIA_SOURCE) {
        await player.unload();
        say('unsupported');
        await stop();
        return;
      }
      video.play().catch(() => {}); // autoplay may be refused; the controls stay
    });
    close.addEventListener('click', () => { msg.hidden = true; stop(); });
  }

  function init() {
    if (!window.shaka) return;
    shaka.polyfill.installAll();
    register();
    document.querySelectorAll('.preview').forEach(setup);
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else init();
})();
