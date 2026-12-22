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
const VIEWS = ['progress', 'review', 'finish'];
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
  mig.textContent = done ? '✓' : '2';
  $('#nav-progress').classList.toggle('done', done);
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
  // The page refreshes itself: keep the keyboard focus and the place in the log.
  const at = document.activeElement, sig = (e) => e.id || e.textContent;
  const keep = at && app.contains(at) ? [at.tagName, sig(at)] : null;
  const log = app.querySelector('.log'), top = log ? log.scrollTop : 0;
  app.replaceChildren(view);
  if (top && app.querySelector('.log')) app.querySelector('.log').scrollTop = top;
  if (keep && !focus) { const e = [...app.querySelectorAll(keep[0])].find((x) => sig(x) === keep[1]); if (e) e.focus({ preventScroll: true }); }
  updateApplyBar();
  document.title = 'Hopover: ' + ({ review: 'review config', progress: 'migrate', finish: 'finish' })[S.view];
  if (focus) $('#main').focus({ preventScroll: true });
}

// ---- progress view ----------------------------------------------------------
const PHASES = [['prepare', 'Prepare'], ['copy', 'First copy'], ['cutover', 'Cutover'], ['start', 'Start here'], ['verify', 'Verify']];
const ST = {
  done: ['good', '✓', 'Done'], skipped: ['good', '✓', 'Already done'], running: ['good', '●', 'Running'],
  failed: ['must', '!', 'Failed'], interrupted: ['warn', '!', 'Interrupted'], pending: ['', '○', 'Waiting'],
};
function stepBadge(st) { const [k, sym, w] = ST[st] || ST.pending; return badge(k, sym, w); }

function overallStatus(p) {
  if (p.approval) return badge('warn', '!', 'Waiting for you');
  if (p.verified) return badge('good', '✓', 'Verified');
  if (!p.running && p.steps.some((s) => s.phase === 'verify' && s.status === 'failed')) return badge('must', '!', 'Not verified');
  if (p.steps.some((s) => s.status === 'failed')) return badge('must', '!', 'Failed: fix and run again');
  if (p.running) return badge('good', '●', 'Running');
  if (p.steps.some((s) => s.status === 'interrupted')) return badge('warn', '!', 'Interrupted');
  return badge('', '■', 'Not running');
}

// The next command to run, or null when every step is done. After the cutover the script can go on
// from where it is with "start" or "verify"; nothing on the old server is touched again.
function scriptCmd(p, a) {
  const s = p.script || './migrate.sh';
  return 'sudo ' + (s.startsWith('/') || s.startsWith('./') ? s : './' + s) + ' ' + a;
}
function cap(s) { return s.charAt(0).toUpperCase() + s.slice(1); }
function cutStarted(p) { return p.steps.some((s) => s.phase === 'cutover' && s.status !== 'pending'); }
function nextPhase(p) {
  for (const [ph] of PHASES) {
    const st = p.steps.filter((s) => s.phase === ph);
    if (st.length && !st.every((s) => s.status === 'done' || s.status === 'skipped')) return ph;
  }
  return null;
}

// ---- "do this now": one box per page, always the same shape ---------------------
function srvTag(where, host) { return h('span', { class: 'srv ' + where }, where === 'old' ? 'OLD server' : 'NEW server', host ? h('span', { class: 'mono', text: host }) : null); }
function cmdBlock(where, cmd) {
  return h('div', { class: 'cmdbox' },
    h('div', { class: 'cmdhead' }, h('span', { class: 'small muted', text: 'Run in a terminal on the' }), srvTag(where, where === 'new' && S.prog ? S.prog.host : ''), copyBtn(cmd)),
    h('pre', { class: 'cmd', tabindex: '0', 'aria-label': 'Command for the ' + where + ' server', text: cmd }));
}
function nowBox(o) {
  return h('section', { class: 'panel now' + (o.warn ? ' warn' : ''), 'aria-label': 'Do this now' },
    h('p', { class: 'nowlabel' }, o.warn ? '! ' : '', o.wait ? 'Nothing to do right now' : 'Do this now'),
    h('h2', { text: o.title }), o.text ? h('p', { class: 'muted', text: o.text }) : null,
    o.cmd ? cmdBlock(o.where, o.cmd) : null,
    o.link ? h('p', null, h('a', { class: 'btn primary', href: o.link[0], text: o.link[1] })) : null,
    o.next ? h('p', { class: 'small' }, h('strong', { text: 'After that: ' }), h('span', { class: 'muted', text: o.next })) : null);
}
const PHASE_TEXT = {
  prepare: ['Prepare this server', 'Checks both servers, installs what is missing and fetches the images. The old server keeps running and is not changed.', 'the first copy.'],
  copy: ['Make the first copy', 'Copies the files while the old apps keep running, so that the downtime later is short.', 'the cutover. It asks for your approval on this page.'],
  cutover: ['Start the cutover', 'The command only asks at first: nothing stops until you approve it here or in the terminal.', 'approve on this page. The old apps stop, the last changes are copied and the apps start here.'],
  start: ['Start the apps here', 'The old apps are stopped and the final copy is done, but the apps are not all running here yet.', 'the script verifies the result.'],
  verify: ['Run the verification again', 'The apps were started here, but the verification has not passed.', 'the Finish page opens when it passes.'],
};
function reviewLeft() { const rv = S.rev; return rv && rv.has_plan ? rv.changes.filter((c) => c.applicable && !c.applied).length : 0; }
function nowProgress(p) {
  const ph = nextPhase(p);
  const none = p.plan && p.plan.warning ? cap(p.plan.warning) : '';
  if (p.running) return nowBox({ wait: true, title: 'The script is working', text: 'You can leave this page open or close it. The script does not depend on it.', next: (ph === 'cutover' || ph === 'start') ? 'the apps start here and the script verifies them.' : 'this box shows the next command when the script stops.' });
  if (p.verified) {
    const rv = S.rev, n = reviewLeft();
    if (n || (rv && rv.configured && rv.can_build && !rv.has_plan)) return nowBox({ title: 'Verification passed. Review the copied config', text: n ? n + ' place' + (n > 1 ? 's' : '') + ' in the config still point' + (n > 1 ? '' : 's') + ' at the old server.' : 'Check whether the copied config still mentions the old server\'s address.', link: ['#review', 'Open Review'], next: 'test the copies and move DNS (see Finish).' });
    return nowBox({ title: 'Verification passed. See what is left for you', text: 'The apps run here. Testing, DNS and the scheduled jobs are up to you.', link: ['#finish', 'Open Finish'] });
  }
  if (none && ph && cutStarted(p)) return nowBox({ warn: true, title: ph === 'verify' ? 'Not verified: no app was started here' : 'Go back: this script starts no app here', text: none, where: 'new', cmd: scriptCmd(p, 'rollback-old'), next: 'scan the old server again with sudo while its apps are running, save the selection and generate a new script.' });
  if (none) return nowBox({ warn: true, title: 'Stop: this script would start no app', text: none, where: 'old', cmd: 'sudo ./hopover scan', next: 'open the selection page again, save, and generate a new script. Only if the apps are meant to stay stopped, go on with ' + scriptCmd(p, ph) + '.' });
  if (!ph) return nowBox({ wait: true, title: 'Waiting for the script', text: 'No steps are known yet.' });
  const bad = p.steps.find((s) => s.status === 'failed'), cut = p.steps.find((s) => s.status === 'interrupted');
  const [title, text, next] = PHASE_TEXT[ph];
  if (bad && ph === 'verify') return nowBox({ warn: true, title: 'Verification did not pass', text: 'The list of checks below says what is wrong. Fix it, then verify again. To go back to the old server instead, see “If something is wrong”.', where: 'new', cmd: scriptCmd(p, 'verify'), next });
  if (bad) return nowBox({ warn: true, title: 'A step failed: ' + (bad.desc || bad.id), text: 'Nothing on the old server was deleted. The log says why it failed. Fix the cause, then run the same command again: finished steps are skipped and the failed one is retried.', where: 'new', cmd: scriptCmd(p, ph) });
  if (cut) return nowBox({ warn: true, title: 'The script was interrupted: ' + (cut.desc || cut.id), text: 'Nothing is lost. The same command goes on from this step.', where: 'new', cmd: scriptCmd(p, ph) });
  return nowBox({ title, text, where: 'new', cmd: scriptCmd(p, ph), next });
}
function nowReview(rv) {
  if (rv.apply_blocked) return nowBox({ title: 'Do the cutover first', text: 'You can read the proposed changes here, but they can only be applied after the cutover: its final copy replaces these files.', link: ['#progress', 'Go to Migrate'], next: 'come back here and apply them.' });
  if (!rv.has_plan) return rv.can_build ? nowBox({ title: 'Press “Check the config” below', text: 'It only reads. It lists the places that still mention the old server.' }) : null;
  const n = reviewLeft();
  if (n) return nowBox({ title: 'Tick the changes you want and apply them', text: n + ' change' + (n > 1 ? 's' : '') + ' left to look at. Every changed file is backed up first, and you can undo.', next: 'restart the apps that read the changed files, then go to Finish.' });
  return nowBox({ title: 'Nothing left to apply here', text: 'Go on with testing and DNS.', link: ['#finish', 'Open Finish'] });
}

const CHECK = { ok: ['good', '✓', 'Passed'], bad: ['must', '!', 'Problem'], skip: ['warn', '?', 'Not checked'], note: ['warn', '!', 'Look at this'] };
function checksPanel(p) {
  if (!p.checks || !p.checks.length) return null;
  const n = (k) => p.checks.filter((c) => c.result === k).length;
  const order = ['bad', 'skip', 'note', 'ok'];
  const sum = [[n('ok'), 'passed'], [n('bad'), 'with a problem'], [n('skip'), 'not checked'], [n('note'), 'to look at']].filter(([x]) => x).map(([x, t]) => x + ' ' + t).join(', ');
  return h('section', { class: 'panel', 'aria-label': 'What was verified' },
    h('header', null, h('h2', { text: 'What was verified' }), h('p', { text: sum })),
    h('ul', { class: 'rows plain' }, [...p.checks].sort((a, b) => order.indexOf(a.result) - order.indexOf(b.result)).map((c) => h('li', { class: 'crow' }, badge(...CHECK[c.result]), h('span', { text: cap(c.text) })))));
}
function manualPanel(p) {
  if (!p.manual || !p.manual.length) return null;
  return h('section', { class: 'panel', 'aria-label': 'Work for you' },
    h('header', null, h('h2', null, 'Do these by hand ', h('span', { class: 'count', text: String(p.manual.length) })), badge('warn', '!', 'Not done by Hopover')),
    h('ul', { class: 'notes' }, p.manual.map((m) => h('li', { class: 'note' }, h('p', { class: 'what', text: cap(m) })))));
}

function phaseBars(p) {
  const rows = PHASES.map(([ph, name]) => {
    const st = p.steps.filter((s) => s.phase === ph);
    const n = st.length, d = st.filter((s) => s.status === 'done' || s.status === 'skipped').length;
    const pct = n ? Math.round((d / n) * 100) : 0;
    const fill = h('span', { class: 'fill' });
    fill.dataset.w = String(pct); fill.hidden = pct === 0;
    return h('li', { class: 'bar' + (n && d === 0 && !st.some((s) => s.status === 'running') ? ' off' : '') },
      h('span', { class: 'nm', text: name }),
      h('span', { class: 'track', role: 'progressbar', 'aria-label': name, 'aria-valuemin': '0', 'aria-valuemax': '100', 'aria-valuenow': String(pct) }, fill),
      h('span', { class: 'sz', text: n ? d + ' of ' + n : '—' }));
  });
  const ul = h('ul', { class: 'bars', 'aria-label': 'Progress by phase' }, rows);
  queueMicrotask(() => ul.querySelectorAll('.fill').forEach((f) => { f.style.width = f.dataset.w + '%'; }));
  return ul;
}

function names(a) { return a.length ? h('span', { class: 'mono small', text: a.join(', ') }) : h('span', { class: 'muted', text: 'nothing' }); }
// What the script says it will do. An empty list here is the sign of a bad scan.
function planList(p) {
  if (!p.plan) return h('p', null, 'The script will ', h('strong', { text: 'stop the selected containers on the old server' }), ', dump the databases, do a final copy and start everything here.');
  const line = (where, what, a) => h('li', null, h('div', { class: 'planwhat' }, srvTag(where), h('strong', { text: what + (a.length ? ' (' + a.length + ')' : '') })), names(a));
  return h('div', { class: 'stack8' },
    p.plan.warning ? h('div', { class: 'callout warn', role: 'alert' }, h('strong', { text: 'Do not approve yet' }), h('p', { text: cap(p.plan.warning) })) : null,
    h('ul', { class: 'planlist' },
      line('old', 'Stops', p.plan.stop), p.plan.dump.length ? line('old', 'Dumps PostgreSQL in', p.plan.dump) : null, line('new', 'Starts', p.plan.start)),
    p.manual.length ? h('p', { class: 'small' }, badge('warn', '!', p.manual.length + ' left to you'), ' ', h('span', { class: 'muted', text: 'The script does not do everything. Read “Do these by hand” below first.' })) : null);
}

function approvalPanel(p) {
  const a = p.approval;
  const isCut = a.id === 'cutover';
  return h('section', { class: 'panel approval', 'aria-label': 'Waiting for your approval' },
    h('p', { class: 'nowlabel', text: '! Do this now' }), h('div', { class: 'ap-head' }, badge('warn', '!', 'Waiting for you'), h('h2', { text: isCut ? 'Approve the cutover' : 'Approve starting the copies here' })),
    isCut ? planList(p) : null,
    isCut
      ? h('p', null, 'Nothing on the old server is deleted, and ', h('code', { text: 'rollback-old' }), ' puts it back. ', h('strong', { text: 'The downtime clock starts when the first old app stops.' }))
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
        await poll(true);
      } catch (e) {
        if (e.expired) return;
        err.textContent = e.message; go.disabled = inp.value.trim() !== a.word;
        if (e.status === 409) { await poll(true); }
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
  out.push(h('details', { class: 'panel logbox', open: S.logOpen, ontoggle: (e) => { S.logOpen = e.target.open; } }, h('summary', null, 'Log (last lines, secrets hidden)'), h('pre', { class: 'log', tabindex: '0', 'aria-label': 'Script log', text: p.log.join('\n') || 'Nothing yet.' })));
  return out;
}


// ---- link to the old server (pairing) -----------------------------------------
async function pairOpen() {
  S.busy.pair = true; render(false);
  try { S.offer = await api('POST', '/api/pair/start'); say('Pairing is open. A one-time code is shown.'); }
  catch (e) { if (!e.expired) showBanner('pair', 'warn', 'Could not open pairing: ' + e.message); }
  S.busy.pair = false; await poll(true);
}
async function pairClose() {
  S.busy.pair = true; render(false);
  try { await api('POST', '/api/pair/stop'); S.offer = null; clearBanner('pair'); say('Pairing is closed. The port is shut.'); }
  catch (e) { if (!e.expired) showBanner('pair', 'warn', 'Could not close pairing: ' + e.message); }
  S.busy.pair = false; await poll(true);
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
      cmdBlock('old', 'sudo ./hopover pair join --to ' + o.join_to),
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
  const hero = h('section', { class: 'panel hero', 'aria-label': 'Migration progress' },
    h('div', { class: 'hero-top' },
      h('div', null, h('p', { class: 'big' }, String(p.done), h('small', { text: 'of ' + p.total + ' steps done' })),
        h('p', { class: 'hero-meta', text: p.running ? 'The script is running on this server.' : 'The script is not running.' })),
      h('div', { class: 'scanbox' }, overallStatus(p))),
    phaseBars(p));
  if (p.verified || (!p.running && !p.approval)) S.notice = '';
  const col = [
    p.approval ? approvalPanel(p) : nowProgress(p),
    S.notice ? h('p', { class: 'callout', role: 'status', text: S.notice }) : null,
    hero, p.verified ? null : checksPanel(p), manualPanel(p), stepsPanel(p),
    h('p', { class: 'muted small pausenote', text: 'There is no pause button: a copy cannot be paused safely. Ctrl-C in the terminal stops the script at a safe point, and the same command resumes it.' }),
  ];
  return h('div', { class: 'grid' }, h('div', { class: 'col' }, col), h('div', { class: 'col side' }, sidePanels(p), cutStarted(p) && !p.running && !(p.plan && p.plan.warning) ? wrongPanel(p) : null));
}

// ---- review view ------------------------------------------------------------
async function loadReview() {
  try { S.rev = await api('GET', '/api/review'); S.dnsOn = !!S.rev.dns_on; renderNav(); if (S.prog && !S.dlg) render(false); }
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
    return h('div', { class: 'col' }, nowReview(rv), head, h('section', { class: 'panel state' },
      h('h2', { text: rv.configured ? 'No plan yet' : 'Config review is not set up' }),
      h('p', { class: 'muted', text: rv.message || '' }),
      rv.can_build ? h('p', { class: 'muted', text: 'Press "Check the config" once the first copy has finished.' }) : h('p', { class: 'muted' }, 'Start this page with ', h('code', { text: '--report' }), ', ', h('code', { text: '--selection' }), ' and ', h('code', { text: '--new-ipv4' }), ', or run ', h('code', { text: 'hopover review plan' }), ' in the terminal.')));
  }
  const auto = rv.changes.filter((c) => c.applicable), manual = rv.changes.filter((c) => !c.applicable);
  const todo = auto.filter((c) => !c.applied && !rv.apply_blocked);
  const groups = new Map();
  for (const c of auto) { const k = c.kind === 'file' ? c.file : 'Nginx Proxy Manager'; if (!groups.has(k)) groups.set(k, []); groups.get(k).push(c); }
  const body = [];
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
  return h('div', { class: 'grid' }, h('div', { class: 'col' }, nowReview(rv), head, body), h('div', { class: 'col side' }, side));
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
  return h('button', { class: 'btn small', type: 'button', onclick: async (e) => { const b = e.currentTarget; try { await navigator.clipboard.writeText(text); S.copied = text; b.textContent = '✓ Copied'; say('Copied'); setTimeout(() => { if (S.copied === text) S.copied = ''; }, 6000); } catch (_) { b.textContent = 'Select the text and copy it'; } } }, S.copied === text ? '✓ Copied' : 'Copy');
}
function wrongPanel(p) {
  return h('section', { class: 'panel', 'aria-label': 'If something is wrong' }, h('header', null, h('h2', { text: 'If something is wrong' })),
    h('div', { class: 'stack8' }, h('p', { class: 'muted small', text: 'Rolling back stops the copies here and starts the old server\'s apps again. Nothing is deleted. It is done in the terminal, on purpose.' }),
      cmdBlock('new', scriptCmd(p, 'rollback-old'))));
}
function finishView() {
  const p = S.prog;
  if (!p.verified) {
    const vf = p.steps.some((s) => s.phase === 'verify' && s.status === 'failed');
    return h('div', { class: 'col' }, h('section', { class: 'panel state' }, h('h2', { text: vf ? 'Not verified' : 'Not finished yet' }),
      h('p', { class: 'muted', text: vf ? 'The verification found a problem or had nothing to verify. See what to do on the Migrate page.' : p.steps.some((s) => s.status === 'failed') ? 'The last run stopped with a failed step, so there is nothing to verify yet. Fix it and run the same command again.' : 'This page fills in after the cutover has run and verification has passed.' }),
      h('p', null, h('a', { href: '#progress', class: 'link', text: '← Back to Migrate' }))), vf ? checksPanel(p) : null);
  }
  const rv = S.rev, n = reviewLeft(), skipped = p.checks.filter((c) => c.result === 'skip').length;
  const dt = p.downtime
    ? h('div', null, h('p', { class: 'big' }, fmtDur(p.downtime.ms), h('small', { text: 'downtime' })),
        h('p', { class: 'muted small', text: 'Measured on this server\'s clock: from just before the first old app was stopped until verification passed. It is not a measure of how long your users noticed, and DNS caches can add to it.' }))
    : h('div', null, h('p', { class: 'big' }, '—', h('small', { text: 'downtime' })), h('p', { class: 'muted small', text: 'No figure for this run: the script did not record both ends of it.' }));
  const now = p.jobs_enabled
    ? nowBox({ title: 'Run your backups once and check the result', text: 'The scheduled jobs are enabled here. A backup that has never run on this server is not a backup yet.', next: 'remove the temporary SSH access (last point of the list).' })
    : n ? nowBox({ title: 'Review the copied config first', text: n + ' place' + (n > 1 ? 's' : '') + ' still mention the old server.', link: ['#review', 'Open Review'], next: 'test the copies.' })
    : nowBox({ title: 'Test the copies', text: 'Open your apps on this server\'s address and check that they work and show your data. DNS still points at the old server, whose apps are stopped.', next: 'switch DNS, then enable the jobs. The list below has both.' });
  const left = [
    ['Test the copies.', 'DNS still points at the old server.', null],
    ['Switch DNS.', 'Set the A and AAAA records to this server\'s new addresses. The Review page lists them.', null],
    ['Enable the saved jobs.', p.jobs_enabled ? 'Done on this server.' : 'Only after testing and DNS, so that no job runs twice.', p.jobs_enabled ? null : scriptCmd(p, 'enable-jobs')],
    ['Run your backups once', 'and check the result.', null],
    ['Remove the temporary SSH access.', 'Delete the key from ~/.ssh/authorized_keys on the old server, then delete it here.', null],
  ];
  return h('div', { class: 'grid' },
    h('div', { class: 'col' }, now,
      h('section', { class: 'panel hero', 'aria-label': 'Result' }, h('div', { class: 'hero-top' }, h('div', null, h('p', { class: 'hero-meta', text: 'Migration' }), h('h2', { class: 'bigword', text: 'Verified' })),
        h('div', { class: 'scanbox' }, badge('good', '✓', 'Verification passed'), skipped ? badge('warn', '?', skipped + ' not checked') : null)), dt),
      manualPanel(p),
      h('section', { class: 'panel', 'aria-label': 'What is left for you' }, h('header', null, h('h2', { text: 'What is left for you, in order' })),
        h('ol', { class: 'todo' }, left.map(([a, b, c]) => h('li', null, h('strong', { text: a }), ' ', h('span', { class: 'muted', text: b }), c ? cmdBlock('new', c) : null))))),
    h('div', { class: 'col side' }, checksPanel(p),
      h('section', { class: 'panel', 'aria-label': 'Config review status' }, h('header', null, h('h2', { text: 'Config review' })),
        rv && rv.has_plan ? h('p', null, rv.applied_count + ' change' + (rv.applied_count === 1 ? '' : 's') + ' applied, ' + n + ' still to review, ' + rv.changes.filter((c) => !c.applicable).length + ' to do by hand.')
          : h('p', { class: 'muted', text: 'No config review was made.' }), h('a', { href: '#review', class: 'link', text: 'Open the review →' })),
      wrongPanel(p)));
}

// ---- polling ----------------------------------------------------------------
async function poll(force) {
  try {
    const p = await api('GET', '/api/progress');
    S.prog = p;
    $('#hostchip').hidden = !p.host;
    $('#hostchip').replaceChildren(srvTag('new'), h('b', { class: 'mono', text: p.host || '' }));
    // a question that went away or changed closes the approval dialog
    const key = p.approval ? p.approval.run_id + p.approval.id : '';
    if (S.dlg && S.dlg.key && S.dlg.key !== key) { closeDialog(false); showBanner('apchg', 'info', 'That question was answered or has changed. Nothing was approved from this dialog.'); }
    const asks = key && key !== S.lastApproval;
    if (asks) { say('The script is waiting for your approval.'); S.notice = ''; }
    if (!key && S.lastApproval) { clearBanner('apchg'); }
    S.lastApproval = key;
    clearBanner('poll');
    renderNav();
    // Redraw only when something changed, so that nothing moves under the mouse for no reason.
    const seen = JSON.stringify({ ...p, now: '', old: { ...p.old, checked_at: '' } });
    const same = !force && seen === S.seen && !(p.pair && p.pair.state === 'waiting');
    const fo = document.activeElement, typing = fo && fo.closest && fo.closest('#app') && fo.matches('input,textarea');
    // Selected text or typing holds a redraw back until it ends (S.seen stays old, so the next poll
    // tries again). A new question from the script is shown at once.
    if (!same && S.view !== 'review' && !typing && (asks || force || !String(window.getSelection() || ''))) { S.seen = seen; render(false); }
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
