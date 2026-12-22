// Hopover selection page. All text is inserted with textContent, never as
// HTML, and nothing is loaded from outside this machine.
(() => {
'use strict';

const $ = (s) => document.querySelector(s);
const S = { csrf: '', data: null, sel: new Set(), result: null, saving: false, polling: null, expired: false, evalTimer: null, evalSeq: 0, dirty: false, lastCopied: false };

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

function fmtBytes(n) {
  if (n < 1024) return n + ' B';
  const u = ['KiB', 'MiB', 'GiB', 'TiB']; let i = -1;
  do { n /= 1024; i++; } while (n >= 1024 && i < u.length - 1);
  return (n >= 100 ? n.toFixed(0) : n >= 10 ? n.toFixed(1) : n.toFixed(2)) + ' ' + u[i];
}
function sizeText(it) { return it.size_known || it.size_bytes > 0 ? (it.size_known ? '' : '≥ ') + fmtBytes(it.size_bytes) : 'size unknown'; }
function fmtTime(iso) { if (!iso) return ''; const d = new Date(iso); return isNaN(d) ? iso : d.toLocaleString(); }

// ---- api ----------------------------------------------------------------------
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

// ---- badges -------------------------------------------------------------------
function badge(kind, symbol, text) {
  return h('span', { class: 'badge ' + kind }, h('span', { 'aria-hidden': 'true' }, symbol), text);
}
function stateBadge(st) {
  if (!st) return null;
  const s = st.toLowerCase();
  if (s === 'running' || s === 'in-use' || s === 'enabled' || s.startsWith('high')) return badge('good', '✓', cap(st));
  if (s === 'stopped' || s === 'disabled') return badge('', '■', cap(st));
  if (s === 'partial' || s === 'orphaned' || s.startsWith('low') || s.startsWith('medium')) return badge('warn', '!', cap(st));
  return badge('', '■', cap(st.replace(/-/g, ' ')));
}
function cap(s) { return s.charAt(0).toUpperCase() + s.slice(1); }
function tagBadges(it) {
  return (it.tags || []).filter((t) => t !== (it.state || '').toLowerCase()).map((t) => badge(t === 'orphaned' || t === 'portainer' || t === 'local build' || t === 'anonymous' ? 'warn' : '', t === 'orphaned' || t === 'portainer' || t === 'local build' || t === 'anonymous' ? '!' : '■', t));
}

// ---- selection ----------------------------------------------------------------
function byId(id) { return S.data.items.find((i) => i.id === id); }
function toggle(id, on) { if (on) S.sel.add(id); else S.sel.delete(id); scheduleEval(); }

function scheduleEval() {
  S.dirty = true; S.changed = true;
  renderDerived();
  clearTimeout(S.evalTimer);
  S.evalTimer = setTimeout(async () => {
    const seq = ++S.evalSeq;
    try {
      const r = await api('POST', '/api/evaluate', { selected: [...S.sel] });
      if (seq !== S.evalSeq) return;
      S.result = r; S.dirty = false; renderDerived();
    } catch (e) { if (!e.expired) showBanner('error-eval', 'warn', 'Could not check the selection: ' + e.message); }
  }, 120);
}

function checkbox(it, label) {
  return h('input', { type: 'checkbox', 'aria-label': label || it.name, checked: S.sel.has(it.id), onchange: (e) => toggle(it.id, e.target.checked) });
}

// ---- derived (changes on every click) --------------------------------------------
function renderDerived() {
  const r = S.result || S.data.result;
  // totals + chart
  const hero = $('#hero-total'); if (!hero) return;
  const total = r.total_bytes;
  const parts = fmtBytes(total).split(' ');
  hero.replaceChildren(parts[0], h('small', { text: parts[1] }));
  $('#hero-meta').textContent = r.selected + ' of ' + S.data.items.length + ' items selected' + (r.unknown_sizes ? ' · at least this much: ' + r.unknown_sizes + ' size(s) unknown' : '');
  const projs = S.data.items.filter((i) => i.group === 'Compose projects');
  const max = Math.max(1, ...projs.map((p) => p.size_bytes));
  $('#bars').replaceChildren(...projs.map((p) => {
    const on = S.sel.has(p.id);
    const fill = h('div', { class: 'fill' });
    fill.style.width = Math.max(1, (p.size_bytes / max) * 100) + '%';
    return h('li', { class: 'bar' + (on ? '' : ' off') },
      h('span', { class: 'nm', title: p.name }, p.name, on ? null : h('span', { class: 'tagoff', text: '(not selected)' })),
      h('div', { class: 'track', 'aria-hidden': 'true' }, fill),
      h('span', { class: 'sz', text: sizeText(p) }));
  }));
  renderNow(r);
  renderWarnings(r);
  renderSave(r);
}

function renderWarnings(r) {
  const box = $('#warnings'); if (!box) return;
  const errs = r.warnings.filter((w) => w.severity === 'error');
  const warns = r.warnings.filter((w) => w.severity === 'warn');
  const infos = r.warnings.filter((w) => w.severity === 'info');
  $('#warn-count').textContent = errs.length + warns.length ? (errs.length ? errs.length + ' to fix, ' : '') + warns.length + ' to check' : 'nothing to fix';
  const item = (w) => {
    const it = w.item ? byId(w.item) : null;
    const sev = w.severity === 'error' ? badge('must', '■', 'Must fix') : w.severity === 'warn' ? badge('warn', '!', 'Check') : badge('', 'i', 'Note');
    const fixes = (w.suggest || []).filter((id) => !S.sel.has(id) && byId(id)).map((id) =>
      h('button', { class: 'btn small', type: 'button', onclick: () => { selectIds([id]); } }, 'Select ' + byId(id).name));
    return h('li', { class: 'note ' + w.severity }, sev, h('p', { class: 'what', text: w.message }),
      it ? h('p', { class: 'who', text: it.name }) : null,
      fixes.length ? h('div', { class: 'fix' }, fixes) : null);
  };
  const kids = [];
  if (!errs.length && !warns.length) kids.push(h('p', { class: 'muted', text: 'No problems found with this choice.' }));
  else kids.push(h('ul', { class: 'notes' }, [...errs, ...warns].map(item)));
  if (infos.length) kids.push(h('details', { class: 'more' }, h('summary', { text: infos.length + ' note' + (infos.length > 1 ? 's' : '') + ' for information' }), h('ul', { class: 'notes' }, infos.map(item))));
  box.replaceChildren(...kids);
}

function selectIds(ids) {
  ids.forEach((id) => S.sel.add(id));
  document.querySelectorAll('input[data-id]').forEach((c) => { c.checked = S.sel.has(c.dataset.id); });
  say('Selected ' + ids.map((i) => byId(i).name).join(', '));
  scheduleEval();
}

function renderSave(r) {
  const box = $('#save'); if (!box) return;
  const d = S.data;
  const errs = r.warnings.filter((w) => w.severity === 'error');
  const saved = d.saved;
  const scanning = d.scan.state === 'running';
  const btn = h('button', { class: 'btn primary', type: 'button', id: 'savebtn', 'aria-disabled': (errs.length || scanning || S.saving) ? 'true' : null, 'aria-describedby': 'savehelp', onclick: doSave },
    S.saving ? 'Saving…' : 'Save selection');
  const help = h('p', { class: 'status', id: 'savehelp' });
  if (scanning) help.textContent = 'Wait for the scan to finish before saving.';
  else if (errs.length) help.textContent = 'Fix the ' + errs.length + ' problem' + (errs.length > 1 ? 's' : '') + ' marked “Must fix” to save.';
  else if (r.selected === 0) help.textContent = 'Nothing is selected yet. You can still save an empty selection, but there would be nothing to migrate.';
  else if (saved && saved.for_this_scan && S.changed) help.textContent = 'You changed the selection after saving it. Save again to use the new choice.';
  else if (saved && saved.for_this_scan) help.textContent = 'Saved for this scan at ' + fmtTime(saved.at) + '. Save again if you change the selection.';
  else if (saved || d.restored_from) help.textContent = 'Not saved for this scan yet. An earlier selection was loaded by item name where it still matches.';
  else help.textContent = 'Saves your choice to a file on this server. Nothing is copied, generated or changed on any server.';
  const kids = [h('h2', { text: 'Save selection' }), btn, help,
    h('button', { class: 'btn small', type: 'button', onclick: resetDefaults }, 'Reset to recommended')];
  box.replaceChildren(...kids);
}

function srvTag(where) { return h('span', { class: 'srv ' + where }, where === 'old' ? 'OLD server' : 'NEW server'); }
// One box at the top that always says what to do next, the same as on the new server's page.
function renderNow(r) {
  const box = $('#now'); if (!box) return;
  const d = S.data, saved = d.saved;
  const errs = r.warnings.filter((w) => w.severity === 'error').length;
  let warn = false, wait = false, title, text = '', extra = null, next = '';
  if (d.scan.state === 'running') { wait = true; title = 'Scanning this server'; text = 'It only reads. Your choices are kept.'; }
  else if (r.nothing_running) {
    warn = true; title = 'No selected project is running';
    text = 'Hopover would copy files but start no app on the new server. If your apps are running, this scan is wrong: scan again with sudo before you go on.';
    extra = cmdBox('sudo ./hopover scan');
    next = 'start this page again. Only if the apps are meant to stay stopped, save and go on.';
  } else if (errs) { warn = true; title = 'Fix ' + errs + ' problem' + (errs > 1 ? 's' : '') + ' marked “Must fix”'; text = 'They are in the Warnings list, most with a button that fixes them.'; }
  else if (saved && saved.for_this_scan && !S.changed) {
    const ph = saved.placeholders || [];
    title = 'Write the migration script';
    text = 'Your selection is saved. This command only writes a file; it changes nothing on any server.';
    extra = [cmdBox(saved.command, 'nextcmd'),
      ph.length ? h('p', { class: 'small' }, '! Replace ', ph.map((p, i) => [i ? ', ' : '', h('code', { text: p })]), ' before you run it. ',
        ph.some((p) => p.includes('FINGERPRINT')) ? 'Get the fingerprint with ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub on the old server.' : '') : null];
    next = 'it prints the next steps: a temporary key, copying three files to the NEW server, and running the script there.';
  } else { title = 'Check what is ticked, then save'; text = 'The recommended choice is already ticked. Look at the warnings, change what you want and press “Save selection”.'; next = 'this box shows the command that writes the migration script.'; }
  box.className = 'panel now' + (warn ? ' warn' : '');
  box.replaceChildren(...[h('p', { class: 'nowlabel' }, warn ? '! ' : '', wait ? 'Nothing to do right now' : 'Do this now'), h('h2', { text: title }), h('p', { class: 'muted', text }), extra,
    next ? h('p', { class: 'small' }, h('strong', { text: 'After that: ' }), h('span', { class: 'muted', text: next })) : null].flat().filter(Boolean));
}
function cmdBox(cmd, id) {
  return h('div', { class: 'cmdbox' },
    h('div', { class: 'cmdhead' }, h('span', { class: 'small muted', text: 'Run in a terminal on the' }), srvTag('old'), h('button', { class: 'btn small', type: 'button', onclick: copyCmd }, id && S.lastCopied ? '✓ Copied' : 'Copy command')),
    h('pre', { class: 'cmd', tabindex: '0', id, 'aria-label': 'Command to run next' }, cmd));
}
async function copyCmd(e) {
  const pre = e.target.closest('.cmdbox').querySelector('pre'), t = pre.textContent;
  try { await navigator.clipboard.writeText(t); S.lastCopied = true; e.target.textContent = '✓ Copied'; say('Command copied'); }
  catch (_) { const r = document.createRange(); r.selectNodeContents(pre); const s = getSelection(); s.removeAllRanges(); s.addRange(r); say('Press Ctrl+C to copy the selected command'); }
}

async function doSave() {
  if (S.saving) return;
  const errs = (S.result || S.data.result).warnings.filter((w) => w.severity === 'error');
  if (errs.length || S.data.scan.state === 'running') { say('Cannot save yet. ' + (errs.length ? 'Fix the problems marked Must fix.' : 'A scan is running.')); return; }
  S.saving = true; renderSave(S.result || S.data.result);
  try {
    await api('POST', '/api/save', { selected: [...S.sel] });
    S.lastCopied = false; S.dirty = false; S.changed = false;
    await loadState();
    say('Selection saved. The command to run next is at the top of the page.');
    $('#now').scrollIntoView({ block: 'nearest' });
  } catch (e) { if (!e.expired) showBanner('save', 'warn', 'Could not save: ' + e.message); }
  S.saving = false; renderSave(S.result || S.data.result);
}

function resetDefaults() {
  S.sel = new Set(S.data.items.filter((i) => i.default && !i.new).map((i) => i.id));
  document.querySelectorAll('input[data-id]').forEach((c) => { c.checked = S.sel.has(c.dataset.id); });
  say('Selection reset to the recommended choice'); scheduleEval();
}

// ---- panels -------------------------------------------------------------------
function panel(title, sub, ...body) {
  const hd = h('header', null, h('h2', { text: title }), sub ? h('p', { text: sub }) : null);
  return h('section', { class: 'panel', 'aria-label': title }, hd, body);
}
function row(it, opts = {}) {
  const cb = checkbox(it); cb.dataset.id = it.id;
  return h('li', null, h('label', { class: 'row' }, cb,
    h('span', { class: 'nm' + (opts.sans ? ' sans' : '') }, it.name, it.new ? [' ', badge('new', '+', 'New')] : null),
    h('span', { class: 'dt', text: opts.detail === false ? '' : it.detail || '' }),
    h('span', { class: 'rt' }, stateBadge(it.state), tagBadges(it), opts.size ? h('span', { class: 'size', text: sizeText(it) }) : null)));
}
function list(items, opts) { return h('ul', { class: 'rows' }, items.map((i) => row(i, opts))); }
function of(group) { return S.data.items.filter((i) => i.group === group); }

function projectsPanel() {
  const ps = of('Compose projects');
  if (!ps.length) return panel('Compose projects', null, h('p', { class: 'muted', text: 'No Docker Compose projects were found.' }));
  return panel('Compose projects', 'Each project is moved with its files, volumes and images.',
    h('ul', { class: 'cards' }, ps.map((p) => {
      const cb = checkbox(p); cb.dataset.id = p.id;
      return h('li', null, h('label', { class: 'card' }, cb,
        h('span', { class: 'nm' }, p.name, p.new ? [' ', badge('new', '+', 'New')] : null),
        h('span', { class: 'sum', text: p.summary || '' }),
        h('span', { class: 'path', text: p.detail || '' }),
        h('span', { class: 'meta' }, h('span', { class: 'badges' }, stateBadge(p.state), tagBadges(p)), h('span', { class: 'size', text: sizeText(p) }))));
    })));
}

function attentionPanel() {
  const man = of('Containers needing manual work');
  const att = S.data.attention || [];
  if (!man.length && !att.length) return null;
  const kids = [];
  if (man.length) kids.push(h('p', { class: 'group-title', text: 'Started by hand or by Portainer' }),
    h('p', { class: 'muted', text: 'Hopover cannot recreate these automatically. They are off by default; tick one to be reminded to set it up yourself.' }), list(man, { sans: true, detail: true }));
  if (att.length) kids.push(h('details', { class: 'more' }, h('summary', { text: att.length + ' thing' + (att.length > 1 ? 's' : '') + ' noticed during the scan' }),
    h('ul', { class: 'notes' }, att.map((a) => h('li', { class: 'note' }, a.severity === 'warn' ? badge('warn', '!', 'Check') : badge('', 'i', 'Note'),
      h('p', { class: 'what', text: a.message }), h('p', { class: 'who', text: a.area + (a.item ? ' · ' + a.item : '') }))))));
  return panel('Needs attention', null, kids);
}

function dbPanel() {
  const its = [...of('PostgreSQL'), ...of('SQLite databases'), ...of('Nginx Proxy Manager')];
  if (!its.length) return null;
  const kids = [];
  const g = (t, a) => { if (a.length) kids.push(h('p', { class: 'group-title', text: t }), list(a, { size: true })); };
  g('PostgreSQL · dump and restore', of('PostgreSQL'));
  g('SQLite · copied after the app stops', of('SQLite databases'));
  g('Nginx Proxy Manager · same version kept', of('Nginx Proxy Manager'));
  return panel('Databases and proxy', null, kids);
}

function volumesPanel() {
  const v = of('Volumes');
  if (!v.length) return null;
  return panel('Volumes', 'Orphaned and anonymous volumes are off unless you choose them.', list(v, { size: true }));
}

function jobsPanel() {
  const j = of('Scheduled jobs'), b = of('Backups');
  if (!j.length && !b.length) return null;
  const kids = [];
  if (j.length) kids.push(h('p', { class: 'group-title', text: 'Scheduled jobs · disabled on the old server only at cutover, installed disabled on the new one' }), list(j));
  if (b.length) kids.push(h('p', { class: 'group-title', text: 'Backups found · off unless confidence is high' }), list(b));
  return panel('Jobs and backups', null, kids);
}

// ---- banners ------------------------------------------------------------------
function showBanner(id, kind, text, extra, dismissible = true) {
  let b = document.getElementById('b-' + id);
  if (!b) { b = h('div', { id: 'b-' + id }); $('#banners').append(b); }
  b.className = 'banner' + (kind === 'info' ? ' info' : '');
  b.setAttribute('role', kind === 'info' ? 'status' : 'alert');
  b.replaceChildren(h('span', { class: 'ic', 'aria-hidden': 'true', text: kind === 'info' ? 'i' : '!' }),
    h('div', null, h('strong', { text: text }), extra || null),
    dismissible ? h('button', { class: 'x', type: 'button', 'aria-label': 'Dismiss', onclick: () => b.remove() }, '✕') : h('span'));
}
function clearBanner(id) { const b = document.getElementById('b-' + id); if (b) b.remove(); }

function syncBanners() {
  const d = S.data;
  if (d.partial.length) showBanner('partial', 'warn', 'Partial scan: some parts could not be read, so the list may be incomplete.',
    h('ul', null, d.partial.map((p) => h('li', null, h('code', { text: p.section }), ': ' + p.reason))), false);
  else clearBanner('partial');
  const nw = d.items.filter((i) => i.new);
  if (nw.length) showBanner('new', 'info', nw.length + ' new item' + (nw.length > 1 ? 's' : '') + ' since your last selection. They are left unselected.',
    h('ul', null, nw.slice(0, 8).map((i) => h('li', null, i.name + ' · ' + i.group.toLowerCase())), nw.length > 8 ? h('li', { text: '… and ' + (nw.length - 8) + ' more' }) : null), false);
  else clearBanner('new');
  if (d.gone.length) showBanner('gone', 'warn', d.gone.length + ' item' + (d.gone.length > 1 ? 's' : '') + ' from the earlier scan no longer exist.',
    h('ul', null, d.gone.slice(0, 8).map((i) => h('li', null, i.name))));
  else clearBanner('gone');
  if (d.scan.state === 'failed') showBanner('scanfail', 'warn', 'The new scan was not used. The previous report (' + fmtTime(d.report.generated_at) + ') is still shown and still on disk.',
    h('p', { class: 'muted', text: d.scan.error || 'No further details.' }));
  else clearBanner('scanfail');
  if (d.scan.state === 'running') showBanner('scanning', 'info', 'Scanning this server. This only reads; it changes nothing. It can take a minute.', h('div', { class: 'progress', role: 'progressbar', 'aria-label': 'Scan in progress' }), false);
  else clearBanner('scanning');
  if (d.saved && !d.saved.for_this_scan) showBanner('stale', 'warn', 'Your saved selection belongs to an older scan. Save again to use it with this report.', null, false);
  else clearBanner('stale');
}

// ---- main render ----------------------------------------------------------------
function hostChip() {
  const c = $('#hostchip'), r = S.data.report;
  const pub = r.addresses.find((a) => a.family === 'ipv4' && a.kind === 'public') || r.addresses.find((a) => a.family === 'ipv4') || r.addresses[0];
  c.replaceChildren(srvTag('old'), h('b', { class: 'mono', text: r.hostname }), pub ? h('span', { class: 'mono', text: pub.address }) : null);
  c.hidden = false;
}

function scanBox() {
  const d = S.data, sc = d.scan;
  const running = sc.state === 'running';
  const btn = h('button', { class: 'btn', type: 'button', id: 'scanbtn', 'aria-disabled': (!sc.enabled || running) ? 'true' : null, 'aria-describedby': 'scanhelp', onclick: doScan }, running ? 'Scanning…' : '↻ Scan again');
  const help = h('p', { id: 'scanhelp' }, !sc.enabled ? sc.disabled_reason : 'Last scan ' + fmtTime(d.report.generated_at) + '. Scanning again is read-only; your choices are kept.');
  return h('div', { class: 'scanbox' }, btn, help);
}

async function doScan() {
  if (S.data.scan.state === 'running' || !S.data.scan.enabled) { say(S.data.scan.enabled ? 'A scan is already running.' : S.data.scan.disabled_reason); return; }
  try {
    await api('POST', '/api/scan', { selected: [...S.sel] });
    say('Scan started');
    await loadState();
    poll();
  } catch (e) { if (!e.expired) showBanner('scanerr', 'warn', 'Could not start the scan: ' + e.message); }
}
function poll() {
  clearInterval(S.polling);
  S.polling = setInterval(async () => {
    try {
      const sc = await api('GET', '/api/scan');
      if (sc.state !== 'running') { clearInterval(S.polling); S.polling = null; await loadState(); say(sc.state === 'failed' ? 'The scan failed. The previous report is kept.' : 'Scan finished. The list is updated.'); }
    } catch (e) { clearInterval(S.polling); S.polling = null; }
  }, 1500);
}

function render() {
  const d = S.data, app = $('#app');
  app.setAttribute('aria-busy', 'false');
  hostChip(); syncBanners();
  if (!d.items.length) {
    app.replaceChildren(h('section', { class: 'panel' }, h('div', { class: 'state' },
      h('h2', { text: 'Nothing found to move' }),
      h('p', { class: 'muted', text: d.partial.length ? 'The scan could not read everything (see the notice above), so an empty list may be wrong. Fix the cause and scan again.' : 'The scan did not find any Compose projects, databases, volumes or jobs on ' + d.report.hostname + '.' }),
      scanBox())));
    return;
  }
  const hero = h('section', { class: 'panel hero', 'aria-label': 'Selected to move' },
    h('div', { class: 'hero-top' },
      h('div', null, h('h2', { text: 'Selected to move' }), h('p', { class: 'big', id: 'hero-total', 'aria-live': 'polite' }), h('p', { class: 'hero-meta', id: 'hero-meta' })),
      scanBox()),
    h('ul', { class: 'bars', id: 'bars', 'aria-label': 'Size of each project' }));
  const side = h('div', { class: 'col side' },
    h('section', { class: 'panel savebox', id: 'save', 'aria-label': 'Save selection' }),
    h('section', { class: 'panel', 'aria-label': 'Warnings about this selection' },
      h('header', null, h('h2', { text: 'Warnings' }), h('p', { id: 'warn-count' })), h('div', { id: 'warnings' })),
    attentionPanel());
  const ord = (el, n) => { if (el) el.classList.add('o' + n); return el; };
  const saveP = side.children[0], warnP = side.children[1];
  ord(hero, 1); ord(saveP, 2); ord(warnP, 3);
  const rest = [ord(projectsPanel(), 4), ord(dbPanel(), 5), ord(volumesPanel(), 5), ord(jobsPanel(), 5)];
  const att = side.children[2]; ord(att, 6);
  const main = h('div', { class: 'col' }, hero, rest);
  app.replaceChildren(h('div', { class: 'stack' }, h('section', { class: 'panel now', id: 'now', 'aria-label': 'Do this now' }), h('div', { class: 'grid' }, main, side)));
  renderDerived();
}

// ---- states: expired, error ----------------------------------------------------------
function showExpired() {
  if (S.expired) return; S.expired = true;
  clearInterval(S.polling);
  const app = $('#app'); app.setAttribute('inert', ''); $('#banners').setAttribute('inert', '');
  const dlg = h('div', { class: 'scrim' }, h('div', { class: 'dialog', role: 'alertdialog', 'aria-modal': 'true', 'aria-labelledby': 'dh', 'aria-describedby': 'dd' },
    h('h2', { id: 'dh', tabindex: '-1', text: 'Your session ended' }),
    h('p', { id: 'dd', class: 'muted', text: 'For safety this page signs out when it has been idle, or when the access link has been replaced. Your choices on this page were not lost on the server.' }),
    h('p', null, 'In the terminal where ', h('code', { text: 'hopover select' }), ' is running, press ', h('kbd', { text: 'Enter' }), ' to print a new link, then open it.')));
  $('#modal-root').replaceChildren(dlg);
  $('#dh').focus();
}

function showError(msg) {
  $('#app').setAttribute('aria-busy', 'false');
  $('#app').replaceChildren(h('section', { class: 'panel', role: 'alert' }, h('div', { class: 'state' },
    h('h2', { text: 'Could not load the report' }),
    h('p', { class: 'muted', text: msg }),
    h('p', { class: 'muted', text: 'Nothing was changed. Check that the report file still exists and was written by hopover scan, then try again.' }),
    h('button', { class: 'btn primary', type: 'button', onclick: () => { boot(); } }, 'Try again'))));
}

// ---- load ---------------------------------------------------------------------
async function loadState() {
  const d = await api('GET', '/api/state');
  S.data = d;
  if (!S.dirty) { S.sel = new Set(d.selected); S.result = d.result; }
  if (d.scan.state === 'running' && !S.polling) poll();
  const focusId = document.activeElement && document.activeElement.id;
  render();
  if (focusId) { const e = document.getElementById(focusId); if (e && e.getAttribute('aria-disabled') !== 'true') e.focus(); }
}

async function boot() {
  try {
    const s = await api('GET', '/api/session');
    S.csrf = s.csrf;
    await loadState();
  } catch (e) { if (!e.expired) showError(e.message); }
}
boot();
})();
