// Preview of the title's playing recording (S5, ADR-004). The server hands
// out a signed link prefix for one session; every stream request goes
// through a networking plugin that puts the current prefix in front of the
// file. Past half the link's lifetime the plugin renews it in the background
// (requests keep using the link that still works); when nginx answers 410
// (expired: the tab slept, the renewal failed), the request waits for one
// shared renewal and is sent again.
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

  // One opening of the player: its session, current link and renewal. A
  // request, a renewal or a start that outlives its opening (closed,
  // reopened) changes nothing.
  let current = null;

  function opening(fail) {
    return { sid: '', base: '', ttlMs: 0, gotMono: 0, gotWall: 0, renewing: null, retryAt: 0, closed: false, fail };
  }

  function apply(o, g) {
    if (o.closed) return;
    Object.assign(o, { sid: g.sid, base: g.base, ttlMs: g.ttl_s * 1000, gotMono: clock().mono(), gotWall: clock().wall() });
  }

  // aged: the link is past this share of its lifetime, by either clock.
  function aged(o, share) {
    const limit = o.ttlMs * share;
    return clock().mono() - o.gotMono > limit || clock().wall() - o.gotWall > limit;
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

  // timeout: an abort signal after ms (AbortSignal.timeout is missing before Safari 16).
  function timeout(ms) {
    if (AbortSignal.timeout) return AbortSignal.timeout(ms);
    const c = new AbortController();
    setTimeout(() => c.abort(), ms);
    return c.signal;
  }

  async function post(url) {
    let r;
    try {
      r = await fetch(url, {
        method: 'POST', credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'application/json' },
        signal: timeout(10000), // a hung connection counts as a network error
      });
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
  async function renewWithRetry(o) {
    for (let delay = 1000; ; delay *= 2) {
      try {
        return await post(`/admin/stream-sessions/${encodeURIComponent(o.sid)}/renew`);
      } catch (e) {
        const cls = e instanceof RequestFailed ? e.cls : 'network';
        if (cls !== 'network' || delay > 4000 || o.closed) throw renewalError(cls);
        await sleep(delay);
      }
    }
  }

  // renew: one renewal per opening at a time, shared by everyone asking.
  function renew(o) {
    o.renewing ??= renewWithRetry(o)
      .then((g) => apply(o, g))
      .finally(() => { o.renewing = null; });
    return o.renewing;
  }

  const isNetworkRenewal = (e) => e && e.data && e.data[0] && e.data[0].vodRenewal === 'network';

  // renewSoon: the early renewal, in the background. A refusal stops the
  // opening; after a network failure the next try waits 5 s (the 410 path
  // renews anyway once the link really expires).
  function renewSoon(o) {
    if (o.renewing || clock().mono() < o.retryAt) return;
    renew(o).catch((e) => {
      if (o.closed) return;
      if (isNetworkRenewal(e)) o.retryAt = clock().mono() + 5000;
      else o.fail(e.data[0].vodRenewal);
    });
  }

  const httpStatus = (e) => (e && e.code === shaka.util.Error.Code.BAD_HTTP_STATUS ? e.data[1] : 0);

  function plugin(uri, request, type, progress, headers, config) {
    const o = current;
    const stream = o !== null && isOwnStream(uri);
    let inner = null;
    let aborted = false;
    const fetchOp = (u) => {
      if (aborted || (stream && o.closed)) {
        throw new shaka.util.Error(shaka.util.Error.Severity.RECOVERABLE, shaka.util.Error.Category.PLAYER, shaka.util.Error.Code.OPERATION_ABORTED);
      }
      inner = shaka.net.HttpFetchPlugin.parse(u, request, type, progress, headers, config);
      return inner.promise;
    };
    const op = async () => {
      if (!stream) return fetchOp(uri);
      if (aged(o, 0.9)) {
        // (nearly) expired: nginx would answer 410, so wait for the renewal; if
        // its whole retry round fails, the link is gone too: stop, not a second round
        await renew(o);
      } else if (aged(o, 0.5)) {
        renewSoon(o); // the current link still works: do not wait
      }
      const sent = o.base;
      try {
        return await fetchOp(rewrite(uri, sent, location.origin));
      } catch (e) {
        if (httpStatus(e) !== 410) throw e;
        // Another request may have renewed already; otherwise renew (shared by
        // every 410 of this moment, and by a background renewal in flight).
        if (o.base === sent) await renew(o);
        return fetchOp(rewrite(uri, o.base, location.origin));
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
    let o = null;
    let teardown = Promise.resolve(); // the previous player's; the next one waits for it

    const say = (key) => {
      msg.textContent = root.dataset['msg' + key.charAt(0).toUpperCase() + key.slice(1)] || '';
      msg.hidden = false;
    };

    async function stop() {
      if (o) o.closed = true;
      if (current === o) current = null;
      o = null;
      const p = player, u = ui;
      player = ui = null;
      box.hidden = true;
      open.hidden = false;
      open.disabled = false;
      // Shaka's teardown clears the <video>'s source: a new player on the same
      // element must not start before it is done. A second stop (two critical
      // errors in a row) has nothing to destroy and keeps the pending teardown.
      if (u || p) teardown = (u ? u.destroy() : p.destroy()).catch(() => {});
      await teardown;
    }

    function fail(cls) {
      say(cls);
      stop();
    }

    function onError(e) {
      const err = e.detail;
      if (!err || err.severity !== shaka.util.Error.Severity.CRITICAL) return;
      const renewal = err.data && err.data[0] && err.data[0].vodRenewal;
      if (renewal) fail(renewal);
      else if (httpStatus(err) === 403 && isOwnStream(String(err.data[0]))) fail('refresh');
      else fail('network');
    }

    open.addEventListener('click', async () => {
      msg.hidden = true;
      if (!window.MediaSource && !window.ManagedMediaSource) { say('unsupported'); return; }
      open.disabled = true;
      const mine = opening(fail);
      o = mine;
      let g;
      try {
        g = await post(`/admin/titles/${encodeURIComponent(open.dataset.title)}/recording/stream`);
      } catch (e) {
        if (mine.closed) return;
        o = null;
        open.disabled = false;
        say(e instanceof RequestFailed ? e.cls : 'network');
        return;
      }
      await teardown;
      if (mine.closed) return; // closed while starting
      apply(mine, g);
      current = mine;
      open.hidden = true;
      box.hidden = false;
      const p = new shaka.Player();
      player = p;
      p.configure({ streaming: { preferNativeHls: false } });
      p.addEventListener('error', onError);
      await p.attach(video);
      if (mine.closed) return;
      ui = new shaka.ui.Overlay(p, root.querySelector('.preview-box'), video);
      try {
        await p.load(new URL(g.base + g.dash, location.origin).href);
      } catch (e) {
        if (mine.closed) return; // closing interrupts the load: not an error
        const renewal = e && e.data && e.data[0] && e.data[0].vodRenewal;
        fail(renewal || (e && e.code === shaka.util.Error.Code.LOAD_INTERRUPTED ? 'network' : 'unavailable'));
        return;
      }
      if (mine.closed) return;
      if (p.getLoadMode() !== shaka.Player.LoadMode.MEDIA_SOURCE) {
        await p.unload();
        fail('unsupported');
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
