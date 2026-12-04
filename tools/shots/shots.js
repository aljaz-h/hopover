// Takes screenshots of every state of the selection page.
// Usage: node tools/shots/shots.js <shots-binary> <outdir> [only-state...]
const { chromium } = require('playwright');
const { spawn } = require('child_process');
const fs = require('fs'), os = require('os'), path = require('path');

const [bin, outdir, ...only] = process.argv.slice(2);
const golden = JSON.parse(fs.readFileSync(path.join(__dirname, '../../testdata/golden/report.json')));
fs.mkdirSync(outdir, { recursive: true });
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'hop-shots-'));
const clone = (o) => JSON.parse(JSON.stringify(o));
golden.scan.live = true; golden.scan.root = '/';

function writeReport(name, r) { const p = path.join(tmp, name + '.json'); fs.writeFileSync(p, JSON.stringify(r)); return p; }

// the golden report is a live scan of a host; make "Scan again" available by
// serving it as that host (the harness overrides the hostname check).
function start(name, rep, extra = []) {
  const reportPath = writeReport(name, rep);
  const ctl = path.join(tmp, name + '.ctl'); fs.writeFileSync(ctl, 'ok');
  const next = clone(rep);
  next.generated_at = new Date().toISOString();
  // a rescan that finds one new project and loses one
  const np = clone(next.compose_projects[0] || golden.compose_projects[0]);
  np.id = 'project:newapp'; np.name = 'newapp'; np.working_dir = '/srv/newapp'; np.volumes = []; np.services = np.services.slice(0, 1);
  next.compose_projects = next.compose_projects.filter((p) => p.name !== 'stopped').concat([np]);
  next.volumes = next.volumes.filter((v) => !(np.volumes || []).includes(v.id));
  const nextPath = writeReport(name + '-next', next);
  return new Promise((resolve) => {
    const p = spawn(bin, ['--report', reportPath, '--out', path.join(tmp, name + '-sel.json'), '--ctl', ctl, '--scan-report', nextPath, ...extra], { stdio: ['pipe', 'pipe', 'inherit'] });
    let buf = '', base, link;
    p.stdout.on('data', (d) => { buf += d; for (const l of buf.split('\n')) { if (l.startsWith('BASE ')) base = l.slice(5); if (l.startsWith('LINK ') && !link) { link = l.slice(5); resolve({ p, base, link, ctl, reportPath }); } } });
  });
}

const W = { width: 1360, height: 900 };
(async () => {
  const browser = await chromium.launch();
  const run = async (name, fn, opts = {}) => {
    if (only.length && !only.includes(name)) return;
    const srv = await start(name, opts.report || golden, opts.args || []);
    const ctx = await browser.newContext({ viewport: opts.viewport || W, deviceScaleFactor: Number(process.env.SCALE || 2), reducedMotion: 'reduce' });
    const page = await ctx.newPage();
    const errs = [];
    page.on('console', (m) => { if (m.type() === 'error') errs.push(m.text()); });
    page.on('pageerror', (e) => errs.push(String(e)));
    page.on('request', (r) => { const u = new URL(r.url()); if (u.hostname !== '127.0.0.1') errs.push('EXTERNAL REQUEST ' + r.url()); });
    const shot = async (file, o = {}) => { await page.screenshot({ path: path.join(outdir, file + '.png'), fullPage: o.full !== false, ...o }); console.log('  shot', file); };
    try { await fn({ page, srv, shot, ctx }); } finally { if (errs.length) console.log('  CONSOLE/NETWORK PROBLEMS in ' + name + ':', errs); srv.p.kill(); await ctx.close(); }
  };
  const open = async ({ page, srv }) => { await page.goto(srv.link); await page.waitForSelector('#hero-total'); };

  await run('01-normal', async (c) => { await open(c); await c.page.waitForTimeout(300); await c.shot('01-normal'); });

  await run('02-loading', async (c) => {
    await c.page.route('**/api/state', async (r) => { await new Promise((x) => setTimeout(x, 4000)); r.continue(); });
    await c.page.goto(c.srv.link); await c.page.waitForSelector('.skeleton'); await c.shot('02-loading', { full: false });
  });

  await run('03-empty', async (c) => { await open2(c); }, { report: (() => { const r = clone(golden); r.compose_projects = []; r.unmanaged_containers = []; r.volumes = []; r.databases = { postgres: [], sqlite: [] }; r.nginx_proxy_manager = []; r.jobs = []; r.backups = []; r.attention = []; return r; })() });
  async function open2(c) { await c.page.goto(c.srv.link); await c.page.waitForSelector('.state'); await c.shot('03-empty', { full: false }); }

  await run('04-partial', async (c) => { await open(c); await c.shot('04-partial', { full: false }); }, { report: (() => { const r = clone(golden); r.scan.partial = [{ section: 'docker', reason: 'Docker daemon unreachable (permission denied on /var/run/docker.sock)' }, { section: 'crontabs', reason: 'not running as root: other users\' crontabs not read' }]; r.compose_projects.forEach((p) => p.services.forEach((s) => s.containers = [])); return r; })() });

  await run('05-error', async (c) => {
    await c.page.route('**/api/state', (r) => r.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ message: 'The server answered 500: cannot read the report' }) }));
    await c.page.goto(c.srv.link); await c.page.waitForSelector('.state'); await c.shot('05-error', { full: false });
  });

  await run('06-scanning-then-done', async (c) => {
    await open(c);
    // untick one so we can show it is kept by id
    await c.page.getByRole('checkbox', { name: 'whoami', exact: true }).check();
    await c.page.click('#scanbtn'); await c.page.waitForSelector('#b-scanning');
    await c.shot('06-scanning', { full: false });
    await c.page.waitForSelector('#b-scanning', { state: 'detached', timeout: 15000 });
    await c.page.waitForTimeout(300);
    await c.shot('08-after-rescan');
  });

  await run('07-scan-failed', async (c) => {
    await open(c); fs.writeFileSync(c.srv.ctl, 'fail');
    await c.page.click('#scanbtn'); await c.page.waitForSelector('#b-scanfail', { timeout: 15000 });
    await c.shot('07-scan-failed', { full: false });
  });

  await run('09-saved', async (c) => {
    await open(c); await c.page.click('#savebtn'); await c.page.waitForSelector('#nextcmd');
    await c.page.waitForTimeout(200); await c.shot('09-saved-placeholders');
  });
  await run('09b-saved-fp', async (c) => {
    await open(c); await c.page.click('#savebtn'); await c.page.waitForSelector('#nextcmd');
    await c.page.waitForTimeout(200); await c.shot('09b-saved-with-fingerprint', { full: false, clip: { x: 900, y: 0, width: 460, height: 900 } });
  }, { args: ['--fp', 'SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'] });

  await run('10-blocked', async (c) => {
    await open(c); await c.page.getByRole('checkbox', { name: 'app1-db-1' }).uncheck(); await c.page.waitForTimeout(500);
    await c.shot('10-blocked-must-fix', { full: false });
  });

  await run('11-expired', async (c) => {
    await open(c); await c.ctx.clearCookies(); await c.page.click('#scanbtn').catch(() => {});
    await c.page.getByRole('checkbox', { name: 'whoami', exact: true }).check(); await c.page.waitForSelector('.dialog', { timeout: 5000 });
    await c.shot('11-session-expired', { full: false });
  });

  await run('12-gate', async (c) => {
    const p = await c.ctx.newPage(); await p.goto(c.srv.base + '/'); await p.screenshot({ path: path.join(outdir, '12-no-link.png') }); console.log('  shot 12-no-link');
    await c.page.goto(c.srv.link); await c.page.waitForSelector('#hero-total');
    const p2 = await (await browser.newContext({ viewport: { width: 1000, height: 560 } })).newPage();
    await p2.goto(c.srv.link); await p2.screenshot({ path: path.join(outdir, '13-link-used.png') }); console.log('  shot 13-link-used');
  });

  await run('14-mobile', async (c) => { await open(c); await c.shot('14-mobile'); }, { viewport: { width: 390, height: 844 } });

  await run('15-focus', async (c) => {
    await open(c);
    await c.page.keyboard.press('Tab'); await c.shot('15-focus-skip-link', { full: false, clip: { x: 0, y: 0, width: 700, height: 120 } });
    await c.page.focus('#savebtn'); await c.shot('16-focus-save-button', { full: false });
    await c.page.getByRole('checkbox', { name: 'app1', exact: true }).focus(); await c.shot('17-focus-project-card', { full: false });
  });

  await browser.close();
})().catch((e) => { console.error(e); process.exit(1); });
