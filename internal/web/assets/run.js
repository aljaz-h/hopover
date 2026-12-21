// Hopover page for the new server: config review, progress with the cutover approval, finish.
// All text is inserted with textContent, never as HTML, and nothing is loaded from outside
// this machine.
(() => {
'use strict';

const $ = (s) => document.querySelector(s);
const S = { csrf: '', prog: null, rev: null, view: 'progress', expired: false, polling: null, busy: {}, sel: new Set(), edits: {}, editing: new Set(), result: null, dns: null, dnsOn: false, dlg: null, lastApproval: '', notice: '', offer: null };

function h(tag, props, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue;
    if (k === 'class') e.className = v;
    else if (k === 'text') e.textContent = v;
    else if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else e.setAttribute(k, v === true ? '' : String(v));
  }
  for (const c of kids.flat(Infinity)) {
    if (c == null || c === false) continue;
    e.append(c.nodeType ? c : document.createTextNode(String(c)));
  }
  return e;
}
function say(msg) { const l = $('#live'); l.textContent = ''; setTimeout(() => { l.textContent = msg; }, 30); }
function fmtTime(iso) { if (!iso) return ''; const d = new Date(iso); return isNaN(d) ? iso : d.toLocaleTimeString(); }
function fmtDur(ms) {
  const s = Math.round(ms / 1000);
  if (ms < 10000) return (ms / 1000).toFixed(1) + ' s';
  if (s < 60) return s + ' s';
  const m = Math.floor(s / 60), r = s % 60;
  if (m < 60) return m + ' min ' + (r ? r + ' s' : '');
  return Math.floor(m / 60) + ' h ' + (m % 60) + ' min';
}

async function api(method, path, body) {
  const opt = { method, headers: {}, credentials: 'same-origin' };
  if (method === 'POST') { opt.headers['Content-Type'] = 'application/json'; opt.headers['X-CSRF-Token'] = S.csrf; opt.body = JSON.stringify(body || {}); }
  const r = await fetch(path, opt);
  let j = null;
  try { j = await r.json(); } catch (_) { /* not json */ }
  if (r.status === 401) { showExpired(); throw Object.assign(new Error('session'), { expired: true }); }
  if (!r.ok) throw Object.assign(new Error((j && j.message) || ('The server answered ' + r.status)), { status: r.status, body: j });
  return j;
}

function badge(kind, symbol, text) { return h('span', { class: 'badge ' + kind }, h('span', { 'aria-hidden': 'true' }, symbol), text); }

// ---- banners & dialogs ------------------------------------------------------
function showBanner(id, kind, text, extra) {
  let b = document.getElementById('b-' + id);
  if (!b) { b = h('div', { id: 'b-' + id }); $('#banners').append(b); }
  b.className = 'banner' + (kind === 'info' ? ' info' : '');
  b.setAttribute('role', kind === 'info' ? 'status' : 'alert');
  b.replaceChildren(h('span', { class: 'ic', 'aria-hidden': 'true', text: kind === 'info' ? 'i' : '!' }),
    h('div', null, h('strong', { text: text }), extra || null),
    h('button', { class: 'x', type: 'button', 'aria-label': 'Dismiss', onclick: () => b.remove() }, '✕'));
}
function clearBanner(id) { const b = document.getElementById('b-' + id); if (b) b.remove(); }

function closeDialog(restoreFocus = true) {
  const d = S.dlg; S.dlg = null;
  $('#modal-root').replaceChildren();
  $('#app').removeAttribute('inert'); $('#banners').removeAttribute('inert'); document.querySelector('header.top').removeAttribute('inert');
  if (d && restoreFocus && d.opener && document.contains(d.opener)) d.opener.focus();
}
// openDialog builds an accessible modal: focus moves in, Tab stays inside, Esc closes.
function openDialog(opts) {
  closeDialog(false);
  const opener = document.activeElement;
  const close = () => closeDialog(true);
  const box = h('div', { class: 'dialog' + (opts.warn === false ? ' calm' : ''), role: 'dialog', 'aria-modal': 'true', 'aria-labelledby': 'dh' },
    h('h2', { id: 'dh', tabindex: '-1', text: opts.title }), opts.body(close));
  const scrim = h('div', { class: 'scrim', onkeydown: (e) => {
    if (e.key === 'Escape') { e.preventDefault(); close(); return; }
    if (e.key !== 'Tab') return;
    const f = [...box.querySelectorAll('button:not([disabled]),input,a[href],[tabindex="0"]')];
    if (!f.length) return;
    const first = f[0], last = f[f.length - 1];
    if (e.shiftKey && (document.activeElement === first || document.activeElement === box.querySelector('#dh'))) { e.preventDefault(); last.focus(); }
    else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
  } }, box);
  $('#modal-root').replaceChildren(scrim);
  $('#app').setAttribute('inert', ''); $('#banners').setAttribute('inert', ''); document.querySelector('header.top').setAttribute('inert', '');
  S.dlg = { opener, key: opts.key || '' };
  (box.querySelector('[data-first]') || box.querySelector('#dh')).focus();
}

function showExpired() {
  if (S.expired) return; S.expired = true;
  clearInterval(S.polling);
  closeDialog(false);
  $('#app').setAttribute('inert', ''); $('#banners').setAttribute('inert', '');
  const dlg = h('div', { class: 'scrim' }, h('div', { class: 'dialog', role: 'alertdialog', 'aria-modal': 'true', 'aria-labelledby': 'dh', 'aria-describedby': 'dd' },
    h('h2', { id: 'dh', tabindex: '-1', text: 'Your session ended' }),
    h('p', { id: 'dd', class: 'muted', text: 'For safety this page signs out when it has been idle, or when the access link has been replaced. The migration itself is not affected.' }),
    h('p', null, 'In the terminal where ', h('code', { text: 'hopover watch' }), ' is running, press ', h('kbd', { text: 'Enter' }), ' to print a new link, then open it.')));
  $('#modal-root').replaceChildren(dlg);
  $('#dh').focus();
}

// ---- routing ----------------------------------------------------------------
const VIEWS = ['review', 'progress', 'finish'];
function route() {
  const v = (location.hash || '#progress').slice(1);
  S.view = VIEWS.includes(v) ? v : 'progress';
  renderNav(); render(true);
}
function renderNav() {
  const p = S.prog;
  for (const v of VIEWS) {
    const a = $('#nav-' + v);
    a.classList.toggle('current', S.view === v);
    if (S.view === v) a.setAttribute('aria-current', 'step'); else a.removeAttribute('aria-current');
  }
  const fin = $('#nav-finish');
  const done = !!(p && p.verified);
  fin.classList.toggle('off', !done);
  if (!done) { fin.setAttribute('aria-disabled', 'true'); fin.setAttribute('tabindex', '-1'); fin.title = 'Available after verification passes'; }
  else { fin.removeAttribute('aria-disabled'); fin.removeAttribute('tabindex'); fin.removeAttribute('title'); }
  const mig = $('#nav-progress').querySelector('.n');
  mig.textContent = done ? '✓' : '4';
  $('#nav-progress').classList.toggle('done', done);
  const pre = $('#nav-pre');
  const prep = p ? p.steps.filter((s) => s.phase === 'prepare') : [];
  const ok = prep.length > 0 && prep.every((s) => s.status === 'done' || s.status === 'skipped');
  pre.classList.toggle('done', ok); pre.classList.toggle('off', !ok);
  pre.querySelector('.n').textContent = ok ? '✓' : '2';
  $('#nav-pre-sr').textContent = ok ? ', done' : ', not done yet';
  const nr = $('#nav-review'); const rv = S.rev;
  if (rv && rv.has_plan) { const left = rv.changes.filter((c) => c.applicable && !c.applied).length; nr.querySelector('.n').textContent = left ? '3' : '✓'; }
}

function render(focus) {
  if (!S.prog) return;
  const app = $('#app');
  app.removeAttribute('aria-busy');
  let view;
  if (S.view === 'review') view = reviewView();
  else if (S.view === 'finish') view = finishView();
  else view = progressView();
  app.replaceChildren(view);
  updateApplyBar();
  document.title = 'Hopover: ' + ({ review: 'review config', progress: 'migrate', finish: 'finish' })[S.view];
  if (focus) $('#main').focus({ preventScroll: true });
}

// ---- progress view ----------------------------------------------------------
const PHASES = [['prepare', 'Pre-flight'], ['copy', 'First copy'], ['cutover', 'Cutover'], ['start', 'Start here'], ['verify', 'Verify']];
const ST = {
  done: ['good', '✓', 'Done'], skipped: ['good', '✓', 'Already done'], running: ['good', '●', 'Running'],
  failed: ['must', '!', 'Failed'], interrupted: ['warn', '!', 'Interrupted'], pending: ['', '○', 'Waiting'],
};
function stepBadge(st) { const [k, sym, w] = ST[st] || ST.pending; return badge(k, sym, w); }

function overallStatus(p) {
  if (p.approval) return badge('warn', '!', 'Waiting for you');
  if (p.verified) return badge('good', '✓', 'Verified');
  if (p.steps.some((s) => s.status === 'failed')) return badge('must', '!', 'Failed: fix and run again');
  if (p.running) return badge('good', '●', 'Running');
  if (p.steps.some((s) => s.status === 'interrupted')) return badge('warn', '!', 'Interrupted');
  return badge('', '■', 'Not running');
}

function nextCommand(p) {
  const script = p.script || './migrate.sh';
  const cmd = (a) => 'sudo ' + (script.startsWith('/') || script.startsWith('./') ? script : './' + script) + ' ' + a;
  for (const [ph] of PHASES) {
    if (ph === 'verify' || ph === 'start') continue;
    const st = p.steps.filter((s) => s.phase === ph);
    if (st.length && !st.every((s) => s.status === 'done' || s.status === 'skipped')) return cmd(ph);
  }
  return null;
}

function phaseBars(p) {
  const rows = PHASES.map(([ph, name]) => {
    const st = p.steps.filter((s) => s.phase === ph);
    const n = st.length, d = st.filter((s) => s.status === 'done' || s.status === 'skipped').length;
    const pct = n ? Math.round((d / n) * 100) : 0;
    const fill = h('span', { class: 'fill' });
    fill.dataset.w = String(pct);
    return h('li', { class: 'bar' + (n && d === 0 && !st.some((s) => s.status === 'running') ? ' off' : '') },
      h('span', { class: 'nm', text: name }),
      h('span', { class: 'track', role: 'progressbar', 'aria-label': name, 'aria-valuemin': '0', 'aria-valuemax': '100', 'aria-valuenow': String(pct) }, fill),
      h('span', { class: 'sz', text: n ? d + ' of ' + n : '—' }));
  });
  const ul = h('ul', { class: 'bars', 'aria-label': 'Progress by phase' }, rows);
  queueMicrotask(() => ul.querySelectorAll('.fill').forEach((f) => { f.style.width = f.dataset.w + '%'; }));
  return ul;
}

function approvalPanel(p) {
  const a = p.approval;
  const isCut = a.id === 'cutover';
  return h('section', { class: 'panel approval', 'aria-label': 'Waiting for your approval' },
    h('div', { class: 'ap-head' }, badge('warn', '!', 'Waiting for you'), h('h2', { text: isCut ? 'Approve the cutover' : 'Approve starting the copies here' })),
    isCut
      ? h('p', null, 'The script will ', h('strong', { text: 'stop the selected containers on the old server' }), ', dump the databases, do a final copy and start everything here. ', 'Nothing on the old server is deleted, and ', h('code', { text: 'rollback-old' }), ' puts it back. ', h('strong', { text: 'The downtime clock starts when the first old app stops.' }))
      : h('p', null, 'The copies start running here now. Until DNS moves they can talk to live outside services (mail, webhooks, payment APIs). Make sure that is what you want.'),
    h('div', { class: 'ap-act' },
      h('button', { class: 'btn primary', type: 'button', onclick: (e) => openApproval(p.approval, e.currentTarget) }, isCut ? 'Review and approve the cutover…' : 'Review and approve…'),
      h('span', { class: 'muted small', text: 'Or answer in the terminal where the script is waiting (type yes). Either one works, once.' })));
}

function openApproval(a) {
  const key = a.run_id + a.id;
  openDialog({ title: a.id === 'cutover' ? 'Approve the cutover?' : 'Approve starting the copies?', key, body: (close) => {
    const inp = h('input', { type: 'text', id: 'apword', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', 'aria-describedby': 'apw-help', 'data-first': '' });
    const err = h('p', { class: 'form-err', role: 'alert' });
    const go = h('button', { class: 'btn primary', type: 'button', disabled: true }, a.id === 'cutover' ? 'Approve cutover' : 'Approve start');
    inp.addEventListener('input', () => { go.disabled = inp.value.trim() !== a.word; });
    const submit = async () => {
      if (inp.value.trim() !== a.word) return;
      go.disabled = true; err.textContent = '';
      try {
        await api('POST', '/api/approve', { run_id: a.run_id, id: a.id, word: inp.value.trim() });
        closeDialog(false); say('Approved. The script continues.');
        S.notice = 'Approved from this page. The script is continuing.';
        await poll();
      } catch (e) {
        if (e.expired) return;
        err.textContent = e.message; go.disabled = inp.value.trim() !== a.word;
        if (e.status === 409) { await poll(); }
      }
    };
    go.addEventListener('click', submit);
    inp.addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); submit(); } });
    return h('div', { class: 'dlg-body' },
      h('p', { class: 'muted' }, 'This approval is for run ', h('code', { text: a.run_id.slice(0, 8) }), ' only and works once. A later run, or a second click, needs a new approval.'),
      h('p', null, a.id === 'cutover' ? 'The old server\'s selected apps stop as soon as you approve.' : 'The copies start as soon as you approve.'),
      h('label', { for: 'apword', id: 'apw-help' }, 'To confirm, type ', h('code', { text: a.word })),
      inp, err,
      h('div', { class: 'dlg-act' }, h('button', { class: 'btn', type: 'button', onclick: close }, 'Cancel'), go));
  } });
}

function stepsPanel(p) {
  const groups = PHASES.map(([ph, name]) => [name, p.steps.filter((s) => s.phase === ph)]).filter(([, s]) => s.length);
  return h('section', { class: 'panel', 'aria-label': 'Steps' },
    h('header', null, h('h2', null, 'Steps ', h('span', { class: 'count', text: p.done + ' of ' + p.total + ' done' }))),
    groups.map(([name, st]) => h('div', null,
      h('p', { class: 'group-title', text: name }),
      h('ul', { class: 'steplist' }, st.map((s) => h('li', { class: 'stp ' + s.status },
        h('span', { class: 'sb' }, stepBadge(s.status)),
        h('span', { class: 'sd' }, h('span', { class: 'nm', text: s.desc || s.id }), h('span', { class: 'id mono', text: s.id }),
          s.note && s.status === 'running' ? h('span', { class: 'sn mono', text: s.note }) : null,
          s.detail && (s.status === 'failed' || s.status === 'interrupted') ? h('span', { class: 'sn bad', text: s.detail }) : null),
        h('span', { class: 'st muted', text: s.finished ? fmtTime(s.finished) : s.started ? fmtTime(s.started) : '' })))))));
}

function sidePanels(p) {
  const out = [];
  if (p.transfer) {
    const t = p.transfer;
    const fill = h('span', { class: 'fill' }); fill.dataset.w = String(t.percent);
    queueMicrotask(() => { fill.style.width = t.percent + '%'; });
    out.push(h('section', { class: 'panel', 'aria-label': 'Current copy' }, h('header', null, h('h2', { text: 'Copying now' })),
      h('div', { class: 'bar' }, h('span', { class: 'nm', text: t.percent + '%' }), h('span', { class: 'track', role: 'progressbar', 'aria-label': 'Current file copy', 'aria-valuemin': '0', 'aria-valuemax': '100', 'aria-valuenow': String(t.percent) }, fill), h('span', { class: 'sz', text: t.rate })),
      h('p', { class: 'muted small', text: 'About ' + t.eta + ' left for this transfer.' })));
  }
  const pp = pairPanel(p); if (pp) out.push(pp);
  const old = p.old;
  out.push(h('section', { class: 'panel', 'aria-label': 'Old server' }, h('header', null, h('h2', { text: 'Old server' }), old && old.reachable ? badge('good', '✓', old.source === 'paired' ? 'Reporting' : 'Reachable') : badge('', '■', 'Not checked')),
    old && old.reachable
      ? (old.containers.length ? h('ul', { class: 'rows plain' }, old.containers.map((c) => h('li', { class: 'orow' }, h('span', { class: 'mono', text: c.name }), c.state === 'running' ? badge('good', '●', 'Running') : badge('', '■', c.state)))) : h('p', { class: 'muted', text: 'No containers.' }))
      : h('p', { class: 'muted', text: (old && old.error) || 'Waiting for the first check.' })));
  out.push(h('details', { class: 'panel logbox' }, h('summary', null, 'Log (last lines, secrets hidden)'), h('pre', { class: 'log', tabindex: '0', 'aria-label': 'Script log', text: p.log.join('\n') || 'Nothing yet.' })));
  return out;
}


// ---- link to the old server (pairing) -----------------------------------------
async function pairOpen() {
  S.busy.pair = true; render(false);
  try { S.offer = await api('POST', '/api/pair/start'); say('Pairing is open. A one-time code is shown.'); }
  catch (e) { if (!e.expired) showBanner('pair', 'warn', 'Could not open pairing: ' + e.message); }
  S.busy.pair = false; await poll();
}
async function pairClose() {
  S.busy.pair = true; render(false);
  try { await api('POST', '/api/pair/stop'); S.offer = null; clearBanner('pair'); say('Pairing is closed. The port is shut.'); }
  catch (e) { if (!e.expired) showBanner('pair', 'warn', 'Could not close pairing: ' + e.message); }
  S.busy.pair = false; await poll();
}
function minsLeft(iso) { const s = Math.max(0, Math.round((new Date(iso) - Date.now()) / 1000)); return Math.floor(s / 60) + ' min ' + (s % 60) + ' s'; }
function pairPanel(p) {
  const pr = p.pair; if (!pr) return null;
  if (pr.state !== 'waiting') S.offer = null;
  const busy = !!S.busy.pair;
  const rep = pr.report ? h('p', { class: 'small', role: 'status' }, pr.report.ok
    ? ['Report received: ', h('span', { class: 'mono', text: pr.report.path }), pr.report.note ? ' (' + pr.report.note + ')' : '']
    : 'A report was refused: ' + (pr.report.note || 'not readable')) : null;
  const closeBtn = h('button', { class: 'btn small', type: 'button', disabled: busy, onclick: pairClose }, 'Close pairing (shuts the port)');
  let head, body;
  if (pr.state === 'waiting') {
    head = badge('warn', '!', 'Waiting for the old server');
    const o = S.offer;
    body = o ? [
      h('p', { class: 'muted small', text: 'Open TCP port ' + o.port + ' on this server\'s firewall for the old server, and close it afterwards. The code works once and expires in ' + minsLeft(pr.expires) + '.' }),
      h('p', { class: 'group-title', text: 'On the old server run' }),
      h('div', { class: 'cmdrow' }, h('pre', { class: 'cmd codebox', tabindex: '0', text: 'sudo hopover pair join --to ' + o.join_to }), copyBtn('sudo hopover pair join --to ' + o.join_to)),
      h('p', { class: 'group-title', text: 'and paste this one-time code' }),
      h('div', { class: 'cmdrow' }, h('pre', { class: 'cmd codebox', tabindex: '0', 'aria-label': 'One-time pairing code', text: o.code }), copyBtn(o.code)),
      h('p', { class: 'muted small' }, 'This server\'s certificate fingerprint: ', h('span', { class: 'mono', text: pr.fingerprint }), '. The old server prints the same one when it connects.'),
    ] : [h('p', { class: 'muted small', text: 'A code is live, but it is shown only once and this page no longer has it. Close pairing and open it again for a new code.' })];
  } else if (pr.state === 'paired' || pr.state === 'quiet') {
    const pe = pr.peer;
    head = pr.state === 'paired' ? badge('good', '✓', 'Linked') : badge('warn', '!', 'Quiet');
    body = [
      h('p', null, 'The old server calls itself ', h('strong', { class: 'mono', text: pe.host }), ' and connected from ', h('span', { class: 'mono', text: pe.remote }), '. Check that this is your old server.'),
      pr.state === 'quiet' ? h('p', { class: 'callout warn small', role: 'status', text: 'Nothing has arrived from the old server for ' + pe.age_sec + ' s. It may be busy, offline or the link may be down. It reconnects by itself; the container list below falls back to the SSH check until then.' })
        : h('p', { class: 'muted small', text: 'Last message ' + pe.age_sec + ' s ago' + (pr.phase ? ' · ' + ({ scanning: 'scanning', idle: 'idle', 'report-sent': 'report sent' })[pr.phase] : '') + '. Read-only: the old server never runs anything this page sends.' }),
      pr.error ? h('p', { class: 'muted small', text: 'The old server says: ' + pr.error }) : null,
    ];
  } else {
    head = badge('', '■', 'Not open');
    body = [h('p', { class: 'muted small', text: pr.reason ? 'Pairing closed: ' + pr.reason + '.' : 'Pairing lets the old server send its report and live container states over an encrypted link, with a one-time code. Nothing listens until you open it.' })];
  }
  const act = pr.state === 'off' ? h('button', { class: 'btn small primary', type: 'button', disabled: busy, onclick: pairOpen }, 'Open pairing (new code)') : closeBtn;
  return h('section', { class: 'panel', 'aria-label': 'Link to the old server' }, h('header', null, h('h2', { text: 'Link to the old server' }), head), body, rep, act);
}

function progressView() {
  const p = S.prog;
  const nxt = nextCommand(p);
  const hero = h('section', { class: 'panel hero', 'aria-label': 'Migration progress' },
    h('div', { class: 'hero-top' },
      h('div', null, h('p', { class: 'big' }, String(p.done), h('small', { text: 'of ' + p.total + ' steps done' })),
        h('p', { class: 'hero-meta', text: p.running ? 'The script is running on this server.' : 'The script is not running.' })),
      h('div', { class: 'scanbox' }, overallStatus(p))),
    phaseBars(p));
  const notes = [];
  if (p.verified || (!p.running && !p.approval)) S.notice = '';
  if (S.notice) notes.push(h('p', { class: 'callout', role: 'status', text: S.notice }));
  if (!p.running && nxt && !p.approval) notes.push(h('div', { class: 'callout' }, h('strong', { text: 'Next step' }), h('p', { class: 'muted small', text: 'Run this on this server, in a terminal:' }), h('pre', { class: 'cmd', tabindex: '0', text: nxt })));
  if (p.steps.some((s) => s.status === 'failed') && !p.running) notes.push(h('div', { class: 'callout warn' }, h('strong', { text: 'A step failed.' }), h('p', { class: 'muted small', text: 'Nothing on the old server was deleted. Fix the cause, then run the same command again: finished steps are skipped and the failed one is retried. To put the old server back, use rollback-old in the terminal.' })));
  if (p.verified) notes.push(h('div', { class: 'callout' }, h('strong', { text: 'Verification passed.' }), h('p', null, h('a', { href: '#finish', class: 'link', text: 'See what is left to do →' }))));
  notes.push(h('p', { class: 'muted small pausenote', text: 'There is no pause button: a copy cannot be paused safely. Ctrl-C in the terminal stops the script at a safe point, and the same command resumes it.' }));
  return h('div', { class: 'grid' },
    h('div', { class: 'col' }, hero, p.approval ? approvalPanel(p) : null, h('div', { class: 'stack' }, notes), stepsPanel(p)),
    h('div', { class: 'col side' }, sidePanels(p)));
}

// ---- review view ------------------------------------------------------------
async function loadReview() {
  try { S.rev = await api('GET', '/api/review'); S.dnsOn = !!S.rev.dns_on; renderNav(); if (S.view === 'review') render(false); }
  catch (e) { if (!e.expired) showBanner('rev', 'warn', 'Could not read the config review: ' + e.message); }
}

function diff(c, after) {
  return h('div', { class: 'diff', role: 'group', 'aria-label': 'Before and after' },
    h('div', { class: 'dl del' }, h('span', { class: 'mk', 'aria-hidden': 'true', text: '−' }), h('span', { class: 'sr-only', text: 'Before: ' }), h('code', { text: c.before })),
    h('div', { class: 'dl add' }, h('span', { class: 'mk', 'aria-hidden': 'true', text: '+' }), h('span', { class: 'sr-only', text: 'After: ' }), h('code', { text: after })));
}

function changeCard(c) {
  const checked = S.sel.has(c.id);
  const where = c.kind === 'file' ? [h('span', { class: 'mono', text: c.file }), h('span', { class: 'muted mono', text: ':' + c.line })]
    : [h('span', { text: 'Nginx Proxy Manager · ' + (c.npm_kind || '').replace('-', ' ') + ' · ' }), h('strong', { text: c.name }), h('span', { class: 'muted mono', text: ' · ' + c.field })];
  const editing = S.editing.has(c.id);
  const cur = S.edits[c.id] != null ? S.edits[c.id] : c.after;
  const blocked = !!(S.rev && S.rev.apply_blocked);
  const box = c.applicable && !c.applied && !blocked
    ? h('input', { type: 'checkbox', 'aria-label': 'Apply change ' + c.id, checked, onchange: (e) => { if (e.target.checked) S.sel.add(c.id); else S.sel.delete(c.id); updateApplyBar(); } })
    : h('span', { class: 'nobox', 'aria-hidden': 'true' });
  const edit = editing ? h('div', { class: 'editbox' },
    h('label', { for: 'ed-' + c.id, text: 'Your replacement text (only this text can be changed)' }),
    h('input', { type: 'text', id: 'ed-' + c.id, class: 'mono', value: cur, autocomplete: 'off', spellcheck: 'false', 'data-first': '', oninput: (e) => { S.edits[c.id] = e.target.value; const dd = e.target.closest('.chg').querySelector('.dl.add code'); dd.textContent = e.target.value; } }),
    h('p', { class: 'muted small', text: 'Never put a secret here. Hopover refuses lines that hold one, and refuses YAML that would stop parsing. Nothing is written until you apply.' }),
    h('button', { class: 'btn small', type: 'button', onclick: () => { delete S.edits[c.id]; S.editing.delete(c.id); render(false); document.getElementById('edit-' + c.id)?.focus(); } }, 'Use the proposed text instead')) : null;
  const err = S.result && S.result.failed && S.result.failed[c.id];
  return h('li', { class: 'chg' + (c.applied ? ' applied' : '') + (!c.applicable ? ' manual' : ''), id: 'chg-' + c.id },
    h('div', { class: 'chg-top' }, box,
      h('div', { class: 'chg-what' }, h('div', { class: 'chg-where' }, where), h('div', { class: 'badges' }, h('span', { class: 'mono muted small', text: c.id }), badge('', '■', c.reason === 'domain' ? 'domain' : 'address'),
        c.applied ? badge('good', '✓', 'Applied') : null, !c.applicable ? badge('warn', '!', 'Manual') : null, S.edits[c.id] != null && editing ? badge('new', '✎', 'Edited') : null))),
    !c.applicable ? h('p', { class: 'muted small', text: c.manual }) : null,
    diff(c, editing ? cur : c.after),
    edit,
    c.applicable && !c.applied && !editing && !blocked ? h('button', { class: 'btn small', id: 'edit-' + c.id, type: 'button', onclick: () => { S.editing.add(c.id); S.edits[c.id] = c.after; render(false); document.getElementById('ed-' + c.id)?.focus(); } }, 'Edit first') : null,
    err ? h('p', { class: 'form-err', role: 'alert', text: 'Not applied: ' + err }) : null);
}

function updateApplyBar() {
  const n = [...S.sel].length;
  const b = $('#applybtn'); if (!b) return;
  b.disabled = n === 0 || !!S.busy.apply;
  b.textContent = n ? 'Apply ' + n + ' selected change' + (n > 1 ? 's' : '') + '…' : 'Select changes to apply';
}

function reviewView() {
  const rv = S.rev;
  if (!rv) return h('section', { class: 'panel' }, h('p', { class: 'muted', text: 'Reading the config review…' }));
  const head = h('section', { class: 'panel', 'aria-label': 'Config review' },
    h('header', null, h('h2', { text: 'Review the copied config' }),
      rv.can_build ? h('button', { class: 'btn small', type: 'button', disabled: !!S.busy.build, onclick: buildPlan }, S.busy.build ? 'Checking…' : (rv.has_plan ? 'Check again' : 'Check the config')) : null),
    h('p', { class: 'muted', text: 'Looks for the old server\'s addresses and domains in the copied compose files, env files and proxy hosts, and proposes changes. Nothing changes until you apply. Lines with secrets are never shown or changed here.' }));
  if (!rv.configured || !rv.has_plan) {
    return h('div', { class: 'col' }, head, h('section', { class: 'panel state' },
      h('h2', { text: rv.configured ? 'No plan yet' : 'Config review is not set up' }),
      h('p', { class: 'muted', text: rv.message || '' }),
      rv.can_build ? h('p', { class: 'muted', text: 'Press "Check the config" once the first copy has finished.' }) : h('p', { class: 'muted' }, 'Start this page with ', h('code', { text: '--report' }), ', ', h('code', { text: '--selection' }), ' and ', h('code', { text: '--new-ipv4' }), ', or run ', h('code', { text: 'hopover review plan' }), ' in the terminal.')));
  }
  const auto = rv.changes.filter((c) => c.applicable), manual = rv.changes.filter((c) => !c.applicable);
  const todo = auto.filter((c) => !c.applied && !rv.apply_blocked);
  const groups = new Map();
  for (const c of auto) { const k = c.kind === 'file' ? c.file : 'Nginx Proxy Manager'; if (!groups.has(k)) groups.set(k, []); groups.get(k).push(c); }
  const body = [];
  if (rv.apply_blocked) body.push(h('section', { class: 'panel callout warn', role: 'status' }, h('strong', { text: 'Look now, apply after the cutover' }), h('p', { class: 'muted small', text: rv.apply_blocked })));
  if (rv.notes.length) body.push(h('section', { class: 'panel' }, h('ul', { class: 'notes' }, rv.notes.map((n) => h('li', { class: 'note' }, h('span', { class: 'what', text: n }))))));
  if (!rv.changes.length) body.push(h('section', { class: 'panel state' }, h('h2', { text: 'Nothing to change' }), h('p', { class: 'muted', text: 'No old addresses or domains were found in the reviewed config.' })));
  if (auto.length) body.push(h('section', { class: 'panel', 'aria-label': 'Proposed changes' },
    h('header', null, h('h2', null, 'Proposed changes ', h('span', { class: 'count', text: rv.apply_blocked ? auto.length + ' waiting for the cutover' : rv.applied_count + ' applied, ' + todo.length + ' to review' })),
      h('div', { class: 'btnrow' },
        todo.length ? h('button', { class: 'btn small', type: 'button', onclick: () => { todo.forEach((c) => S.sel.add(c.id)); render(false); } }, 'Select all') : null,
        todo.length ? h('button', { class: 'btn small', type: 'button', onclick: () => { S.sel.clear(); render(false); } }, 'Select none') : null)),
    [...groups.entries()].map(([k, cs]) => h('div', null, h('p', { class: 'group-title mono', text: k }), h('ul', { class: 'chgs' }, cs.map(changeCard)))),
    todo.length ? h('div', { class: 'applybar' }, h('button', { class: 'btn primary', id: 'applybtn', type: 'button', disabled: true, onclick: confirmApply }, 'Select changes to apply')) : null,
    rv.applied_count ? h('div', { class: 'undobar' }, h('button', { class: 'btn', type: 'button', disabled: !!S.busy.undo, onclick: confirmUndo }, 'Undo everything applied here'), h('span', { class: 'muted small', text: 'Restores the original files from their .hopover-bak copies and the old proxy values.' })) : null));
  if (manual.length) body.push(h('section', { class: 'panel', 'aria-label': 'Manual changes' }, h('header', null, h('h2', null, 'Do these by hand ', h('span', { class: 'count', text: String(manual.length) }))),
    h('p', { class: 'muted small', text: 'Hopover will not apply these.' }), h('ul', { class: 'chgs' }, manual.map(changeCard))));
  const side = [dnsPanel(rv)];
  return h('div', { class: 'grid' }, h('div', { class: 'col' }, head, body), h('div', { class: 'col side' }, side));
}

function dnsPanel(rv) {
  const on = S.dnsOn;
  const recs = rv.dns_records || [];
  const tog = h('input', { type: 'checkbox', id: 'dnson', checked: on, 'aria-describedby': 'dnshelp', onchange: async (e) => {
    try { const r = await api('POST', '/api/dns/toggle', { on: e.target.checked }); S.dnsOn = r.on; if (!r.on) S.dns = null; render(false); }
    catch (er) { if (!er.expired) showBanner('dns', 'warn', er.message); e.target.checked = !e.target.checked; } } });
  return h('section', { class: 'panel', 'aria-label': 'DNS records' }, h('header', null, h('h2', { text: 'DNS records' })),
    recs.length ? h('div', null, h('p', { class: 'muted small', text: 'Hopover never changes DNS. Set these at your DNS provider after you have tested the new server:' }),
      h('table', { class: 'dnst' }, h('thead', null, h('tr', null, ['Name', 'Type', 'Value', on && S.dns ? 'Now' : ''].map((x) => h('th', { scope: 'col', text: x })))),
        h('tbody', null, recs.map((r) => {
          const res = S.dns && S.dns.find((x) => x.name === r.name && x.type === r.type.toUpperCase());
          return h('tr', null, h('td', { class: 'mono', text: r.name }), h('td', { text: r.type }), h('td', { class: 'mono', text: r.value }),
            on && S.dns ? h('td', null, res ? (res.match ? badge('good', '✓', 'Points here') : badge('warn', '!', res.error ? 'No answer' : 'Not yet')) : '') : null);
        })))) : h('p', { class: 'muted', text: 'No DNS records to set: no old public address was found in the reviewed config, or the plan has not been made.' }),
    h('div', { class: 'dnsopt' }, h('label', { class: 'switch' }, tog, h('span', { text: ' Check DNS from this server' })),
      h('p', { id: 'dnshelp', class: 'muted small', text: on ? 'On. This is the only part of Hopover that looks up names on the internet. It asks your resolver only for the names listed above.' : 'Off. Hopover looks up nothing on the internet unless you turn this on.' }),
      on && recs.length ? h('button', { class: 'btn small', type: 'button', disabled: !!S.busy.dns, onclick: checkDNS }, S.busy.dns ? 'Checking…' : 'Check now') : null));
}

async function checkDNS() {
  S.busy.dns = true; render(false);
  try { const r = await api('POST', '/api/dns/check'); S.dns = r.results; say('DNS checked'); } catch (e) { if (!e.expired) showBanner('dns', 'warn', e.message); }
  S.busy.dns = false; render(false);
}
async function buildPlan() {
  S.busy.build = true; render(false); clearBanner('rev');
  try { S.rev = await api('POST', '/api/review/build'); S.result = null; S.sel = new Set([...S.sel].filter((id) => S.rev.changes.some((c) => c.id === id && c.applicable && !c.applied))); say('Config checked'); }
  catch (e) { if (!e.expired) showBanner('rev', 'warn', 'Could not check the config: ' + e.message); }
  S.busy.build = false; render(false); updateApplyBar();
}
function confirmApply() {
  const ids = [...S.sel]; if (!ids.length) return;
  const chosen = S.rev.changes.filter((c) => ids.includes(c.id));
  openDialog({ title: 'Apply ' + ids.length + ' change' + (ids.length > 1 ? 's' : '') + '?', warn: false, body: (close) => {
    const err = h('p', { class: 'form-err', role: 'alert' });
    const go = h('button', { class: 'btn primary', type: 'button', 'data-first': '' }, 'Apply now');
    go.addEventListener('click', async () => {
      go.disabled = true; err.textContent = '';
      const edits = {}; for (const id of ids) if (S.editing.has(id) && S.edits[id] != null) edits[id] = S.edits[id];
      try {
        S.busy.apply = true;
        const r = await api('POST', '/api/review/apply', { ids, edits });
        S.rev = r.review; S.result = { failed: r.failed };
        for (const id of r.applied) { S.sel.delete(id); S.editing.delete(id); delete S.edits[id]; }
        closeDialog(false); S.busy.apply = false; render(false);
        const nf = Object.keys(r.failed).length;
        say(r.applied.length + ' applied' + (nf ? ', ' + nf + ' not applied' : ''));
        if (nf) showBanner('applyfail', 'warn', nf + ' change' + (nf > 1 ? 's were' : ' was') + ' not applied. The reason is shown on each one.');
        else clearBanner('applyfail');
      } catch (e) { S.busy.apply = false; if (e.expired) return; err.textContent = e.message; go.disabled = false; }
    });
    return h('div', { class: 'dlg-body' },
      h('p', { class: 'muted', text: 'Each file is backed up next to the original as name.hopover-bak and replaced in one step. You can undo from this page.' }),
      h('ul', { class: 'applylist' }, chosen.map((c) => h('li', null, h('span', { class: 'mono', text: c.id + ' ' }), c.kind === 'file' ? c.file + ':' + c.line : c.name + ' ' + c.field, S.editing.has(c.id) ? h('strong', { text: ' (edited)' }) : null))),
      err, h('div', { class: 'dlg-act' }, h('button', { class: 'btn', type: 'button', onclick: close }, 'Cancel'), go));
  } });
}
function confirmUndo() {
  openDialog({ title: 'Undo the applied changes?', warn: false, body: (close) => {
    const err = h('p', { class: 'form-err', role: 'alert' });
    const go = h('button', { class: 'btn primary', type: 'button', 'data-first': '' }, 'Undo');
    go.addEventListener('click', async () => {
      go.disabled = true; S.busy.undo = true;
      try { const r = await api('POST', '/api/review/undo'); S.rev = r.review; S.result = null; closeDialog(false); S.busy.undo = false; render(false);
        if (r.errors.length) showBanner('undo', 'warn', 'Some changes could not be restored:', h('ul', null, r.errors.map((x) => h('li', { text: x })))); else { clearBanner('undo'); say('Restored'); } }
      catch (e) { S.busy.undo = false; if (e.expired) return; err.textContent = e.message; go.disabled = false; }
    });
    return h('div', { class: 'dlg-body' }, h('p', { class: 'muted', text: 'Files go back to their .hopover-bak originals, unless someone edited them since; those are left alone and reported.' }), err,
      h('div', { class: 'dlg-act' }, h('button', { class: 'btn', type: 'button', onclick: close }, 'Cancel'), go));
  } });
}

// ---- finish view ------------------------------------------------------------
function copyBtn(text) {
  return h('button', { class: 'btn small', type: 'button', onclick: async (e) => { try { await navigator.clipboard.writeText(text); e.target.textContent = 'Copied'; say('Copied'); } catch (_) { e.target.textContent = 'Select the text and copy it'; } } }, 'Copy');
}
function finishView() {
  const p = S.prog;
  if (!p.verified) {
    return h('section', { class: 'panel state' }, h('h2', { text: 'Not finished yet' }),
      h('p', { class: 'muted', text: p.steps.some((s) => s.status === 'failed') ? 'The last run stopped with a failed step, so there is nothing to verify yet. Fix it and run the same command again.' : 'This page fills in after the cutover has run and verification has passed.' }),
      h('p', null, h('a', { href: '#progress', class: 'link', text: '← Back to progress' })));
  }
  const script = p.script && (p.script.startsWith('/') || p.script.startsWith('./')) ? p.script : './' + (p.script || 'migrate.sh');
  const rv = S.rev;
  const dt = p.downtime
    ? h('div', null, h('p', { class: 'big' }, fmtDur(p.downtime.ms), h('small', { text: 'downtime' })),
        h('p', { class: 'muted small', text: 'Measured on this server\'s clock: from just before the first old app was stopped until verification passed (containers running, databases answering, SQLite intact). It is not a measure of how long your users noticed, and DNS caches can add to it.' }))
    : h('div', null, h('p', { class: 'big' }, '—', h('small', { text: 'downtime' })), h('p', { class: 'muted small', text: 'No figure for this run: the script did not record both ends of it.' }));
  const left = [
    ['Test the copies.', 'They started with DNS still pointing at the old server.'],
    ['Switch DNS.', 'Set the A and AAAA records to this server\'s new addresses (see the Review step for the list).'],
    ['Enable the saved jobs.', 'After testing: run the enable-jobs command below, then run your backups once and check the result.'],
    ['Remove the temporary SSH access.', 'Delete the key from the old server\'s ~/.ssh/authorized_keys, then delete it here.'],
  ];
  return h('div', { class: 'grid' },
    h('div', { class: 'col' },
      h('section', { class: 'panel hero', 'aria-label': 'Result' }, h('div', { class: 'hero-top' }, h('div', null, h('p', { class: 'hero-meta', text: 'Migration' }), h('h2', { class: 'bigword', text: 'Verified' })), badge('good', '✓', 'Verification passed')), dt),
      h('section', { class: 'panel', 'aria-label': 'What is left for you' }, h('header', null, h('h2', { text: 'What is left for you' })),
        h('ol', { class: 'todo' }, left.map(([a, b]) => h('li', null, h('strong', { text: a }), ' ', h('span', { class: 'muted', text: b })))),
        h('p', { class: 'group-title', text: 'Enable the jobs (after testing)' }), h('div', { class: 'cmdrow' }, h('pre', { class: 'cmd', tabindex: '0', text: 'sudo ' + script + ' enable-jobs' }), copyBtn('sudo ' + script + ' enable-jobs')))),
    h('div', { class: 'col side' },
      h('section', { class: 'panel', 'aria-label': 'Config review status' }, h('header', null, h('h2', { text: 'Config review' })),
        rv && rv.has_plan ? h('p', null, rv.applied_count + ' change' + (rv.applied_count === 1 ? '' : 's') + ' applied, ' + rv.changes.filter((c) => c.applicable && !c.applied).length + ' still to review, ' + rv.changes.filter((c) => !c.applicable).length + ' to do by hand.')
          : h('p', { class: 'muted', text: 'No config review was made.' }), h('a', { href: '#review', class: 'link', text: 'Open the review →' })),
      h('section', { class: 'panel', 'aria-label': 'If something is wrong' }, h('header', null, h('h2', { text: 'If something is wrong' })),
        h('p', { class: 'muted small', text: 'Rolling back stops the copies here and starts the old server\'s apps again. It is done in the terminal, on purpose.' }),
        h('div', { class: 'cmdrow' }, h('pre', { class: 'cmd', tabindex: '0', text: 'sudo ' + script + ' rollback-old' }), copyBtn('sudo ' + script + ' rollback-old')))));
}

// ---- polling ----------------------------------------------------------------
async function poll() {
  try {
    const p = await api('GET', '/api/progress');
    S.prog = p;
    $('#hostchip').hidden = !p.host;
    $('#hostchip').replaceChildren(h('span', { text: 'New server' }), h('b', { class: 'mono', text: p.host || '' }));
    // a question that went away or changed closes the approval dialog
    const key = p.approval ? p.approval.run_id + p.approval.id : '';
    if (S.dlg && S.dlg.key && S.dlg.key !== key) { closeDialog(false); showBanner('apchg', 'info', 'That question was answered or has changed. Nothing was approved from this dialog.'); }
    if (key && key !== S.lastApproval) { say('The script is waiting for your approval.'); S.notice = ''; }
    if (!key && S.lastApproval) { clearBanner('apchg'); }
    S.lastApproval = key;
    clearBanner('poll');
    renderNav();
    if (S.view !== 'review' && !String(window.getSelection() || '')) { const fo = document.activeElement; if (!(fo && fo.closest && fo.closest('#app') && fo.matches('input,textarea'))) render(false); }
  } catch (e) { if (!e.expired) showBanner('poll', 'warn', 'Cannot reach Hopover on this server right now. Retrying.'); }
}

async function start() {
  try {
    const s = await api('GET', '/api/session'); S.csrf = s.csrf;
    await poll(); await loadReview();
    if (!location.hash) { const p = S.prog; location.replace('#' + (p && p.verified ? 'finish' : 'progress')); }
    route();
    window.addEventListener('hashchange', () => { if (S.dlg) closeDialog(false); route(); if (S.view === 'review') loadReview(); });
    S.polling = setInterval(() => { if (!document.hidden && !S.expired) poll(); }, 2000);
    document.addEventListener('visibilitychange', () => { if (!document.hidden && !S.expired) poll(); });
  } catch (e) { if (!e.expired) { $('#app').removeAttribute('aria-busy'); $('#app').replaceChildren(h('section', { class: 'panel state' }, h('h2', { text: 'Could not load' }), h('p', { class: 'muted', text: e.message }))); } }
}
start();
})();
