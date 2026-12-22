// Processing status of the title's recording. While the recording waits or
// is processed, the page asks the server every 5 s and updates the
// percentage and the time left; when the state changes it reloads, so the
// section shows the new state and its buttons. Loaded before Alpine.
document.addEventListener('alpine:init', () => {
  Alpine.data('recording', () => ({
    timer: null,

    init() {
      if (this.$root.dataset.active !== 'true') return;
      this.timer = setInterval(() => this.poll(), 5000);
    },

    destroy() { clearInterval(this.timer); },

    async poll() {
      let s;
      try {
        const r = await fetch(this.$root.dataset.statusUrl, { headers: { Accept: 'application/json' }, cache: 'no-store' });
        if (!r.ok) return;
        s = await r.json();
      } catch (e) {
        return; // offline or signed out: try again on the next tick
      }
      if (s.final || s.status !== this.$root.dataset.status) {
        clearInterval(this.timer);
        location.reload();
        return;
      }
      if (s.status !== 'running') return;
      const { pct, bar, eta, etaWrap } = this.$refs;
      if (pct) pct.textContent = s.pct;
      if (bar) bar.value = s.pct;
      if (eta && etaWrap) {
        eta.textContent = s.eta;
        etaWrap.hidden = !s.eta;
      }
    },
  }));
});
