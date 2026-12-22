// Recording upload in the title form: resumable (tus) with progress, pause,
// resume, cancel and resume after a reload. Texts come from data-msg-*
// attributes, translated in the template. Loaded before Alpine.
document.addEventListener('alpine:init', () => {
  const lang = document.documentElement.lang || 'pl';
  const num = new Intl.NumberFormat(lang, { maximumFractionDigits: 1 });
  const fill = (tpl, vals) => tpl.replace(/\{(\w+)\}/g, (m, k) => (k in vals ? vals[k] : m));
  const size = (b) => (b >= 1 << 30 ? num.format(b / (1 << 30)) + ' GB' : num.format(b / (1 << 20)) + ' MB');
  const eta = (sec) => {
    if (sec < 60) return '< 1 min';
    const m = Math.round(sec / 60);
    return m < 60 ? m + ' min' : Math.floor(m / 60) + ' h ' + (m % 60) + ' min';
  };
  const guard = (e) => { e.preventDefault(); e.returnValue = ''; };

  Alpine.data('upload', () => ({
    state: 'idle', // idle | ready | uploading | paused | saving | error
    pct: 0,
    msg: '',
    upload: null,
    shown: 0,      // when the progress text last changed
    startedAt: 0,
    startedBytes: 0,

    t(key) { return this.$root.dataset['msg' + key] || ''; },

    // An upload left unfinished in this browser is named on page load, so the
    // editor knows to pick that same file (tus-js-client keeps it in localStorage).
    init() {
      // Created more than this ago, it is probably swept and is not announced. The record
      // is kept: the server sweeps by the last chunk, not by creation, so the upload may
      // still be alive, and tus-js-client drops the record itself on the server's 404.
      const maxAge = 7 * 864e5;
      const titleId = this.$root.dataset.titleId;
      const names = [];
      try {
        for (let i = 0; i < localStorage.length; i++) {
          const key = localStorage.key(i);
          if (!key || !key.startsWith('tus::')) continue;
          const u = JSON.parse(localStorage.getItem(key) || 'null');
          const m = u && u.metadata;
          if (!m || m.title_id !== titleId || !m.filename) continue;
          const created = Date.parse(u.creationTime);
          if (!(Date.now() - created < maxAge)) continue;
          if (!names.includes(m.filename)) names.push(m.filename);
        }
      } catch (_) { /* storage unavailable: nothing to show */ }
      if (names.length) this.msg = fill(this.t('Unfinished'), { name: names.join(', ') });
    },

    async pick(file) {
      // While sending, the input is disabled. Before "Send" nothing has gone
      // out yet, so a newly picked file simply replaces the previous one.
      if (this.state === 'uploading' || this.state === 'paused' || this.state === 'saving') return;
      this.upload = null;
      this.msg = '';
      this.pct = 0;
      if (!file) { this.state = 'idle'; return; }
      const root = this.$root.dataset;
      const titleId = root.titleId;
      const up = new tus.Upload(file, {
        endpoint: '/admin/uploads/',
        chunkSize: Number(root.chunk),
        retryDelays: [0, 3000, 10000, 30000, 60000],
        metadata: { title_id: titleId, filename: file.name, filetype: file.type },
        removeFingerprintOnSuccess: true,
        onShouldRetry: (err) => {
          const s = status(err);
          return !s || s === 409 || s === 423 || (s >= 500 && s !== 507);
        },
        onProgress: (sent, total) => this.progress(sent, total),
        onSuccess: () => {
          window.removeEventListener('beforeunload', guard);
          this.state = 'saving';
          this.msg = this.t('Done');
          location.reload();
        },
        onError: (err) => this.fail(err),
      });
      this.upload = up;
      this.state = 'ready';
      try {
        const prev = (await up.findPreviousUploads())
          .filter((p) => p.metadata && p.metadata.title_id === titleId && p.size === file.size)
          .sort((a, b) => (a.creationTime < b.creationTime ? 1 : -1));
        // Another file may have been picked while we looked: never give this
        // file's stored upload to that one (its bytes would extend this upload).
        if (this.upload !== up || this.state !== 'ready') return;
        if (prev.length) {
          up.resumeFromPreviousUpload(prev[0]);
          this.msg = this.t('Found');
        }
      } catch (_) { /* no stored uploads: start fresh */ }
    },

    send() {
      window.addEventListener('beforeunload', guard);
      this.state = 'uploading';
      this.startedAt = Date.now();
      this.startedBytes = -1;
      this.upload.start();
    },

    progress(sent, total) {
      if (this.startedBytes < 0) this.startedBytes = sent;
      this.pct = total ? Math.floor((sent / total) * 100) : 0;
      if (sent === total) { this.state = 'saving'; this.msg = this.t('Saving'); return; }
      const now = Date.now();
      if (now - this.shown < 1000) return;
      this.shown = now;
      let text = fill(this.t('Progress'), { pct: this.pct, done: size(sent), total: size(total) });
      const secs = (now - this.startedAt) / 1000;
      const rate = (sent - this.startedBytes) / secs;
      if (secs > 5 && rate > 0) text += ' · ' + fill(this.t('Eta'), { eta: eta((total - sent) / rate) });
      this.msg = text;
    },

    pause() {
      this.upload.abort();
      window.removeEventListener('beforeunload', guard);
      this.state = 'paused';
      this.msg = this.t('Paused');
    },

    resume() { this.send(); },

    async cancel() {
      if (!confirm(this.t('ConfirmCancel'))) return;
      window.removeEventListener('beforeunload', guard);
      try { await this.upload.abort(true); } catch (_) { /* the server sweeps leftovers */ }
      this.upload = null;
      this.state = 'idle';
      this.pct = 0;
      this.msg = this.t('Cancelled');
      this.$root.querySelector('input[type=file]').value = '';
    },

    fail(err) {
      window.removeEventListener('beforeunload', guard);
      const s = status(err);
      const key = { 413: 'TooLarge', 415: 'FileType', 507: 'NoSpace', 404: 'UnknownTitle', 401: 'Session', 403: 'Session' }[s]
        || (loginPage(err) ? 'Session' : 'Generic');
      this.msg = this.t(key);
      if (key === 'Generic' || key === 'Session') {
        this.state = 'paused'; // "Resume" retries from the stored offset
      } else {
        this.upload = null;
        this.state = 'idle';
        this.$root.querySelector('input[type=file]').value = '';
      }
    },
  }));

  function response(err) { return err && err.originalResponse; }
  function status(err) { const r = response(err); return r ? r.getStatus() : 0; }
  // An expired session answers with a redirect to the login page, which the
  // browser follows: the upload sees the login page instead of a tus reply.
  function loginPage(err) {
    const r = response(err);
    const xhr = r && r.getUnderlyingObject && r.getUnderlyingObject();
    return !!(xhr && typeof xhr.responseURL === 'string' && xhr.responseURL.includes('/admin/login'));
  }
});
