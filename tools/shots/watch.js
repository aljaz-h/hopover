// Drives the real migration page (hopover watch) through its states, checks what it says and
// takes screenshots. The state folder is made up here, but the steps and the plan in it come
// from a really generated script. Nothing is migrated and no server is contacted.
// Usage: node tools/shots/watch.js <hopover-binary> <outdir>
const { chromium } = require('playwright');
const { spawn, execFileSync } = require('child_process');
const fs = require('fs'), os = require('os'), path = require('path');
const [bin, out] = process.argv.slice(2);
fs.mkdirSync(out, { recursive: true });
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'hop-watch-'));
const st = path.join(tmp, 'state');
let fails = 0;
const check = (ok, what, more) => { console.log((ok ? 'PASS  ' : 'FAIL  ') + what + (ok || !more ? '' : '  :: ' + String(more).slice(0, 300))); if (!ok) fails++; };

const golden = JSON.parse(fs.readFileSync(path.join(__dirname, '../../testdata/golden/report.json')));
const SEL = ['project:app1', 'project:stopped', 'project:whoami', 'postgres:app1/db', 'volume:app1_pgdata', 'volume:stopped_data', 'npm:container/npm', 'sqlite:/srv/app1/data/app.db', 'container:legacy-redis'];
// manifests returns the steps.tsv and plan.tsv the generated script would write.
function manifests(name, rep) {
  const f = (x) => path.join(tmp, name + x);
  fs.writeFileSync(f('.json'), JSON.stringify(rep));
  fs.writeFileSync(f('.sel'), JSON.stringify({ schema_version: 1, report_generated_at: rep.generated_at, selected: SEL }));
  const said = execFileSync(bin, ['generate', '--report', f('.json'), '--selection', f('.sel'), '--old-host', '203.0.113.10', '--old-host-fingerprint', 'SHA256:' + 'A'.repeat(43), '--out', f('.sh')]).toString();
  const s = fs.readFileSync(f('.sh'), 'utf8');
  const doc = (tag) => s.split("cat <<'" + tag + "'\n")[1].split('\n' + tag + '\n')[0] + '\n';
  return { steps: doc('MANIFEST'), plan: doc('PLAN'), said };
}
const good = manifests('good', golden);
const blind = JSON.parse(JSON.stringify(golden)); // what a scan without Docker access finds
blind.compose_projects.forEach((p) => { p.state = 'stopped'; p.services.forEach((s) => { s.containers = []; }); });
blind.databases.postgres.forEach((p) => { p.running = false; });
const bad = manifests('blind', blind);
check(/WARNING: no app will be started/.test(bad.said) && !/WARNING/.test(good.said), 'generate warns about a scan without running containers, and only then');

const RUN = 'ab'.repeat(16);
const alive = spawn('sleep', ['600']); // stands in for the running script
const w = (f, b) => fs.writeFileSync(path.join(st, f), b, { mode: 0o600 });
function state({ m = good, upto = '', fail = '', ask = '', checks = '', running = !!ask, jobs = false }) {
  for (const f of fs.readdirSync(st)) fs.rmSync(path.join(st, f), { recursive: true });
  for (const d of ['done', 'logs', 'approvals']) fs.mkdirSync(path.join(st, d));
  w('steps.tsv', m.steps); w('plan.tsv', m.plan); w('main.log', '10:00:00 start  preflight\n10:00:01 done   preflight\n');
  w('pairing.json', JSON.stringify({ old_sudo: 0, log: path.join(st, 'main.log'), script: './migrate.sh' }));
  const ids = m.steps.trim().split('\n').map((l) => l.split('\t')[0]);
  let ev = '';
  for (const id of ids.slice(0, upto ? ids.indexOf(upto) + 1 : 0)) { ev += `2026-01-01T10:00:00Z\tstart\t${id}\t\n2026-01-01T10:00:09Z\tdone\t${id}\t\n`; fs.writeFileSync(path.join(st, 'done', id), 'x'); }
  if (fail) ev += `2026-01-01T10:01:00Z\tstart\t${fail}\t\n2026-01-01T10:01:09Z\tfail\t${fail}\texit 1\n`;
  w('events.log', ev);
  if (checks) w('checks.tsv', checks);
  if (jobs) w('jobs-enabled', '');
  if (upto === 'verify') { w('downtime-start', '1000000\n'); w('downtime-end', '1042000\n'); }
  if (running) w('run.pid', String(alive.pid));
  if (ask) { w('run.id', RUN); w('approval-request.json', JSON.stringify({ run_id: RUN, id: ask, nonce: 'cd'.repeat(16), at: '2026-01-01T10:00:00Z' })); }
}
const planFile = path.join(tmp, 'changes.json');
const change = (id, line) => ({ id, kind: 'file', reason: 'ip', file: '/srv/app1/.env', line, before: 'URL=http://203.0.113.10', after: 'URL=http://198.51.100.20', applicable: true });
fs.writeFileSync(planFile, JSON.stringify({ schema_version: 1, created_at: '2026-01-01T10:00:00Z', root: '/', changes: [change('c001', 3), change('c002', 9)], dns_records: [], notes: [] }), { mode: 0o600 });

(async () => {
  fs.mkdirSync(st, { mode: 0o700 });
  state({});
  const srv = spawn(bin, ['watch', '--state', st, '--addr', '127.0.0.1:0', '--plan', planFile, '--new-ipv4', '198.51.100.20'], { stdio: ['pipe', 'pipe', 'inherit'] });
  let said = '';
  srv.stdout.on('data', (d) => { said += d; });
  for (let i = 0; i < 100 && !/\?t=/.test(said); i++) await new Promise((r) => setTimeout(r, 50));
  check(/ssh .*-L (\d+):127\.0\.0\.1:\1 \S+@198\.51\.100\.20/.test(said) && /refused to connect/.test(said), 'the terminal prints a complete tunnel command and what to do when it fails', said);
  const browser = await chromium.launch();
  const ctx = await browser.newContext({ viewport: { width: 1360, height: 900 }, deviceScaleFactor: Number(process.env.SCALE || 2), reducedMotion: 'reduce' });
  const pg = await ctx.newPage();
  const errs = [];
  pg.on('pageerror', (e) => errs.push(String(e)));
  pg.on('console', (m) => { if (m.type() === 'error') errs.push(m.text()); });
  await pg.goto(said.match(/http:\/\/\S+\?t=\S+/)[0]);
  const shot = (f) => pg.screenshot({ path: path.join(out, f + '.png'), fullPage: true });
  const show = async (view, s) => { state(s); await pg.goto('about:blank'); await pg.goto(said.match(/http:\/\/[^/]+/)[0] + '/#' + view); await pg.waitForSelector('#app:not([aria-busy])'); await pg.waitForTimeout(250); return (await pg.innerText('#app')).replace(/\s+/g, ' '); };
  const now = async () => (await pg.locator('.now').innerText()).replace(/\s+/g, ' ');
  try {
    await show('progress', {}); await shot('w01-prepare');
    check(/Prepare this server/.test(await now()) && /sudo \.\/migrate\.sh prepare/.test(await now()) && /NEW server/.test(await now()), 'fresh: one box with the command and the server it belongs to', await now());
    check((await pg.locator('.steps .t').allInnerTexts()).map((t) => t.split('\n')[0]).join() === 'Scan & select,Migrate,Review,Finish', 'the steps are in the order they are done');

    // the page keeps its place while it refreshes itself
    await pg.locator('.logbox summary').click(); await pg.locator('.now .btn').focus();
    state({ upto: 'preflight' }); await pg.waitForFunction(() => /1\s*of/.test(document.querySelector('.big').textContent), null, { timeout: 8000 });
    check(await pg.locator('.logbox').evaluate((e) => e.open), 'the log stays open when the page refreshes');
    check(await pg.locator('.now .btn').evaluate((e) => e === document.activeElement), 'the keyboard focus stays when the page refreshes');

    await show('progress', { upto: 'jobs-pending' });
    check(await pg.locator('.bar .fill').first().evaluate((e) => e.offsetWidth >= e.parentElement.clientWidth - 1), 'a finished phase has a full progress bar');
    check(!await pg.locator('.bar .fill').last().isVisible(), 'a phase that has not started has an empty bar');
    check(/migrate\.sh cutover/.test(await now()), 'after the first copy: cutover is next', await now());
    let t = await show('progress', { upto: 'jobs-pending', ask: 'cutover' }); await shot('w02-approve-cutover');
    check(/Stops \(\d\).*app1-web-1/.test(t) && /Starts \(\d\).*app1\/web/.test(t) && /legacy-redis/.test(t), 'before approving, the page lists what stops, what starts and the manual work', t);
    check(await pg.locator('.now').count() === 0, 'the approval is the only thing to do');
    // Text left selected must not hide what happens next.
    await show('progress', { upto: 'jobs-pending' });
    await pg.evaluate(() => getSelection().selectAllChildren(document.querySelector('.now .cmd')));
    state({ upto: 'jobs-pending', running: true });
    await pg.waitForTimeout(2600);
    check(/migrate\.sh cutover/.test(await now()), 'selected text is not pulled away by a refresh');
    await pg.evaluate(() => getSelection().removeAllRanges());
    await pg.waitForFunction(() => /script is working/.test(document.querySelector('.now').textContent), null, { timeout: 5000 }).catch(() => {});
    check(/script is working/.test(await now()), 'the held back refresh happens once nothing is selected', await now());
    await pg.evaluate(() => getSelection().selectAllChildren(document.querySelector('.now')));
    state({ upto: 'jobs-pending', ask: 'cutover' });
    check(await pg.waitForSelector('.approval', { timeout: 5000 }).then(() => true, () => false), 'a question from the script is shown even while text is selected');
    await pg.evaluate(() => getSelection().removeAllRanges());
    await show('progress', { upto: 'packages', running: true });
    check(/Nothing to do right now/i.test(await now()), 'while it runs there is nothing to do', await now());
    await show('progress', { upto: 'copy-first', fail: 'volumes' }); await shot('w03-step-failed');
    check(/A step failed/.test(await now()) && /migrate\.sh copy/.test(await now()), 'a failed step names the command that retries it', await now());

    t = await show('progress', { m: bad, upto: 'jobs-pending', ask: 'cutover' }); await shot('w04-approve-empty-plan');
    check(/Do not approve yet/.test(t) && /Starts nothing/.test(t), 'a script that starts nothing: the page says not to approve', t);
    await show('progress', { m: bad, upto: 'jobs-pending' });
    check(/OLD server/.test(await now()) && /hopover scan/.test(await now()), 'a script that starts nothing: scan the OLD server again', await now());
    await show('progress', { m: bad, upto: 'cut-stop-apps', fail: 'cut-stop-db' });
    check(/rollback-old/.test(await now()) && !/hopover scan/.test((await now()).split('After that')[0].replace(/run sudo hopover scan on the old server/, '')), 'nothing to start, but old apps already stopped: rollback comes first', await now());
    const last = (m) => { const a = m.steps.trim().split('\n'); return a[a.length - 2].split('\t')[0]; };
    t = await show('progress', { m: bad, upto: last(bad), fail: 'verify', checks: 'bad\tno app will be started on the new server\n' }); await shot('w05-not-verified');
    check(/Not verified: no app was started/.test(await now()) && /rollback-old/.test(await now()) && !/Verification passed/.test(t), 'nothing started: never "Verified"', t);
    check(await pg.locator('#nav-finish').getAttribute('aria-disabled') === 'true', 'nothing started: Finish stays closed');

    t = await show('review', { upto: 'jobs-pending' }); await shot('w06-review-early');
    check(/Do the cutover first/.test(await now()) && await pg.getByRole('button', { name: 'Edit first' }).count() === 0, 'review before the cutover points to Migrate', await now());
    const CH = 'ok\tapp1/web is running\nok\tPostgreSQL 1 has 1 database(s), as in the dump\nskip\tSQLite /srv/app1/data/app.db: the sqlite3 program is not installed here\n';
    t = await show('progress', { upto: 'verify', checks: CH }); await shot('w07-verified');
    check(/2 places in the config still point/.test(await now()), 'verified: review is next while changes are left', await now());
    check(await pg.locator('#nav-progress').evaluate((e) => getComputedStyle(e).color !== getComputedStyle(e.closest('.app, body')).color && getComputedStyle(e.querySelector('.n')).backgroundColor !== getComputedStyle(e).backgroundColor), 'the current step stays readable once it is done');
    t = await show('review', { upto: 'verify', checks: CH }); await shot('w08-review');
    check(/Tick the changes/.test(await now()) && await pg.getByRole('button', { name: 'Edit first' }).count() === 2, 'review after the cutover can be applied', await now());
    fs.writeFileSync(planFile + '.off', fs.readFileSync(planFile)); fs.rmSync(planFile);
    t = await show('finish', { upto: 'verify', checks: CH }); await shot('w09-finish');
    check(/1 not checked/.test(t) && /sqlite3 program is not installed/.test(t) && /2 passed/.test(t), 'finish says what was not checked', t);
    check(/Do these by hand/i.test(t) && /legacy-redis/.test(t) && /Test the copies/.test(await now()), 'finish lists the manual work and what is first', t);
    await show('finish', { upto: 'verify', checks: CH, jobs: true });
    check(/Run your backups once/.test(await now()), 'after enable-jobs the next thing is the backup', await now());
    await pg.setViewportSize({ width: 390, height: 844 });
    for (const [v, s, f] of [['progress', { upto: 'jobs-pending', ask: 'cutover' }, 'w10-mobile-approve'], ['finish', { upto: 'verify', checks: CH }, 'w11-mobile-finish'], ['progress', {}, 'w12-mobile-prepare']]) {
      await show(v, s); await shot(f);
      check(await pg.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'no sideways scrolling on a phone: ' + f);
    }
    check(errs.length === 0, 'no errors in the browser console', errs.join(' | '));
  } catch (e) { check(false, 'stopped: ' + String(e.message).split('\n')[0]); await shot('w-error'); }
  await browser.close(); srv.kill(); alive.kill(); fs.rmSync(tmp, { recursive: true });
  console.log(fails ? fails + ' FAIL' : 'ALL PASS'); process.exit(fails ? 1 : 0);
})();
