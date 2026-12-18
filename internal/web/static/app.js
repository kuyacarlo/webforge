// WebForge UI glue: toasts, dialogs, popovers, build log follow/timings and the
// auto-open preference. Everything else is plain HTML forms and htmx.
(function () {
  const pref = {
    get(k, d) { try { const v = localStorage.getItem('wf-' + k); return v === null ? d : v === '1'; } catch { return d; } },
    set(k, v) { try { localStorage.setItem('wf-' + k, v ? '1' : '0'); } catch { /* storage blocked */ } },
  };

  // Toasts: Dismiss buttons and HX-Trigger {"wf-toast": "..."} from the server.
  function showToast(msg) {
    const box = document.getElementById('toast');
    if (!box) return;
    const p = document.createElement('p');
    p.setAttribute('role', 'status');
    p.className = 'toast';
    p.textContent = msg + ' ';
    const b = document.createElement('button');
    b.type = 'button';
    b.dataset.dismiss = '';
    b.className = 'min-h-11 border-0 bg-transparent text-link font-[inherit] cursor-pointer';
    b.textContent = 'Dismiss';
    p.appendChild(b);
    box.replaceChildren(p);
  }
  document.body.addEventListener('wf-toast', (e) => showToast(e.detail.value));

  // Dialogs, popovers and dismiss buttons via delegated clicks.
  document.addEventListener('click', (e) => {
    const t = e.target.closest('[data-dismiss],[data-open-dialog],[data-close-dialog],[data-toggle-popover]');
    if (!t) {
      document.querySelectorAll('.popover:not([hidden])').forEach((p) => {
        if (!p.contains(e.target)) closePopover(p);
      });
      return;
    }
    if (t.hasAttribute('data-dismiss')) t.closest('#toast').replaceChildren();
    if (t.dataset.openDialog) document.getElementById(t.dataset.openDialog)?.showModal();
    if (t.hasAttribute('data-close-dialog')) t.closest('dialog')?.close();
    if (t.dataset.togglePopover) {
      const p = document.getElementById(t.dataset.togglePopover);
      if (p.hidden) { p.hidden = false; t.setAttribute('aria-expanded', 'true'); } else closePopover(p);
    }
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') document.querySelectorAll('.popover:not([hidden])').forEach(closePopover);
  });
  function closePopover(p) {
    p.hidden = true;
    document.querySelector('[data-toggle-popover="' + p.id + '"]')?.setAttribute('aria-expanded', 'false');
  }

  // Auto-open preference checkbox on Settings.
  document.querySelectorAll('[data-pref]').forEach((box) => {
    box.checked = pref.get(box.dataset.pref, true);
    box.addEventListener('change', (e) => { e.stopPropagation(); pref.set(box.dataset.pref, box.checked); showToast('Saved on this browser.'); });
  });

  // Code blocks: [data-copy="#id"] copies that element's text.
  document.addEventListener('click', (e) => {
    const b = e.target.closest('[data-copy]');
    if (!b) return;
    const src = document.querySelector(b.dataset.copy);
    if (!src || !navigator.clipboard) return showToast("Couldn't copy here. Select the text instead.");
    navigator.clipboard.writeText(src.innerText.trimEnd()).then(
      () => { b.textContent = 'Copied'; setTimeout(() => { b.textContent = 'Copy'; }, 1500); },
      () => showToast("Couldn't copy here. Select the text instead."));
  });

  // Build page: the engine streams JSON events step {step}, line {line} and
  // done {error}. The SSE extension holds the connection; we render here.
  const main = document.getElementById('build-main');
  const started = {};
  function setStep(key) {
    const rows = [...document.querySelectorAll('#build-steps [data-step]')];
    const ready = key === 'ready';
    const cur = ready ? rows.length : rows.findIndex((r) => r.dataset.step === key);
    if (cur < 0) return;
    const now = Date.now();
    rows.forEach((r, i) => {
      const state = i < cur ? 'done' : i === cur ? 'current' : 'todo';
      if (r.dataset.state === state) return;
      const num = r.querySelector('.step-num');
      const time = r.querySelector('.step-time');
      if (state === 'current') { started[i] = now; time.textContent = '…'; }
      if (state === 'done') {
        num.textContent = '✓';
        const secs = started[i] ? Math.round((now - started[i]) / 1000) : 0;
        time.textContent = secs >= 1 ? secs + 's' : ''; // replayed steps arrive at once: no fake 0s
      }
      r.dataset.state = state;
    });
    const pct = Math.min(100, Math.round(cur * 100 / (rows.length - 1)));
    const bar = document.getElementById('build-bar');
    bar.setAttribute('aria-valuenow', pct);
    bar.firstElementChild.style.width = pct + '%';
  }
  // Log lines are coloured by prefix as on the canvas: hooks amber, errors red.
  function addLine(text) {
    const log = document.getElementById('build-log');
    const span = document.createElement('span');
    span.className = /^\[(hook|capped)\]/.test(text) ? 'text-building' : text.startsWith('[error]') ? 'text-failed' : text.startsWith('[') ? 'text-text-2' : 'text-text';
    span.textContent = text + '\n';
    log.appendChild(span);
    const follow = document.getElementById('follow');
    if (follow && follow.checked) log.scrollTop = log.scrollHeight;
  }
  if (main) {
    document.querySelectorAll('#build-steps [data-state="current"]').forEach((r) => {
      started[[...r.parentElement.children].indexOf(r)] = Date.now();
    });
    main.addEventListener('htmx:sseBeforeMessage', (e) => {
      e.preventDefault();
      let data = {};
      try { data = JSON.parse(e.detail.data || '{}'); } catch { return; }
      if (e.detail.type === 'step') setStep(data.step);
      if (e.detail.type === 'line') addLine(data.line || '');
      if (e.detail.type === 'done') {
        if (!data.error) setStep('ready');
        const q = '?done=1' + (data.error ? '&error=' + encodeURIComponent(data.error) : '');
        htmx.ajax('GET', main.dataset.build + q, { target: '#build-head', select: '#build-head', swap: 'outerHTML' });
      }
    });
  }
  // Open the editor once the head reports ready, unless turned off in Settings.
  document.body.addEventListener('htmx:afterSettle', () => {
    const ready = document.querySelector('[data-build-ready]');
    if (ready && main && pref.get('auto-open', true)) location.href = ready.dataset.buildReady;
  });
})();
