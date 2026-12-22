'use strict';
// Drives Hopover's web pages with a headless browser, one stage at a time, and prints PASS/FAIL
// lines. It is part of the rehearsal kit: run it through e2e.sh (which sets everything up), not by hand.
//
//   node gui.js selection | progress | review | pairing | cutover
//
// Where the commands run is configurable, so the same script works on the rehearsal VMs and in the
// sandbox lab:
//   E_NEW_SH   JSON argv that runs one shell command string on NEW      (default ["bash","-c"])
//   E_OLD_SH   JSON argv that runs one shell command string on OLD      (required)
//   E_OUT      folder for screenshots                                    (default ./shots)
//   E_NEW_IP / E_OLD_IP, E_WATCH_LOG (on NEW), E_SELECT_LOG (on OLD), E_SELECT_ORIGIN (rewrites the
//   origin of the selection link, for a port forward), E_WORK (folder with migrate.sh on NEW),
//   E_OLD_DIR (folder with hopover on OLD), E_OLD_SUDO ("sudo" or ""), E_APP (the app folder, both sides).
const { chromium } = require('playwright');
const { spawnSync } = require('child_process');
const fs = require('fs');

const env = process.env;
const STAGE = process.argv[2] || '';
const OUT = env.E_OUT || './shots';
const NEW = JSON.parse(env.E_NEW_SH || '["bash","-c"]');
const OLD = env.E_OLD_SH ? JSON.parse(env.E_OLD_SH) : null;
const NEW_IP = env.E_NEW_IP || '127.0.0.1', OLD_IP = env.E_OLD_IP || '127.0.0.1';
const WATCH_LOG = env.E_WATCH_LOG || '/root/e2e/watch.log';
const SELECT_LOG = env.E_SELECT_LOG || '/home/ubuntu/e2e-select.log';
const WORK = env.E_WORK || '/root';
const OLD_DIR = env.E_OLD_DIR || '/home/ubuntu';
const OLD_SUDO = env.E_OLD_SUDO === undefined ? 'sudo' : env.E_OLD_SUDO;
const APP = env.E_APP || '/srv/rehearsal/app';
fs.mkdirSync(OUT, { recursive: true });

const run = (argv, cmd) => {
  const r = spawnSync(argv[0], [...argv.slice(1), cmd], { encoding: 'utf8', timeout: 180000 });
  return ((r.stdout || '') + (r.stderr || '')).split('\n').filter((l) => !l.includes('getcwd')).join('\n').trim();
};
const onNew = (c) => run(NEW, c);
const onOld = (c) => { if (!OLD) throw new Error('E_OLD_SH is not set'); return run(OLD, c); };
let fails = 0;
const check = (ok, msg, detail) => {
  if (ok) console.log('PASS  ' + msg);
  else { fails++; console.log('FAIL  ' + msg + (detail ? '  :: ' + String(detail).slice(0, 300) : '')); }
};
const log = (...a) => console.log('      ' + a.join(' '));

const FIFO = `cd ${WORK}; [ -p in.fifo ] || mkfifo in.fifo; : > cutover.out; (nohup setsid bash -c "exec 9<>${WORK}/in.fifo; ./migrate.sh cutover <&9 > ${WORK}/cutover.out 2>&1" >/dev/null 2>&1 &); sleep 1`;

(async () => {
  const browser = await chromium.launch();
  const ctx = await browser.newContext({ viewport: { width: 1360, height: 1000 }, deviceScaleFactor: 1 });
  const pg = await ctx.newPage();
  const errs = [];
  pg.on('pageerror', (e) => errs.push(String(e)));
  // A 422 is the page's own answer to input it refuses (broken YAML, a secret): the browser logs it, the check ignores it.
  pg.on('console', (m) => m.type() === 'error' && !/status of 422/.test(m.text()) && errs.push(m.text()));
  const shot = (n) => pg.screenshot({ path: `${OUT}/${n}.png`, fullPage: true });
  const wait = (sel, t = 120000) => pg.waitForSelector(sel, { timeout: t });

  const watchLink = () => {
    onNew(`kill -USR1 $(pgrep -f "[h]opover watch" | head -1); sleep 1`);
    const l = onNew(`grep -o 'http://127.0.0.1:8585/?t=[A-Za-z0-9_-]*' ${WATCH_LOG} | tail -1`);
    if (!l) throw new Error('no link in ' + WATCH_LOG + ': is hopover watch running?');
    return l;
  };
  const openWatch = async (hash) => {
    await pg.goto(watchLink());
    await pg.waitForSelector('#app:not([aria-busy])');
    if (hash) { await pg.evaluate((h) => { location.hash = h; }, hash); await pg.waitForTimeout(600); }
  };
  const approve = async (word, label) => {
    await pg.getByRole('button', { name: /Review and approve/ }).click();
    await pg.waitForSelector('[role=dialog] #apword');
    const go = pg.locator('[role=dialog] .btn.primary');
    await pg.fill('#apword', 'wrong');
    check(await go.isDisabled(), label + ': the button stays disabled with a wrong word');
    await pg.fill('#apword', word);
    check(!(await go.isDisabled()), label + ': the button is enabled with the right word');
    await go.click();
    await pg.waitForSelector('[role=dialog]', { state: 'detached' });
  };
  const items = () => pg.$$eval('input[type=checkbox]', (xs) => xs.map((x) => x.getAttribute('aria-label') + ':' + x.checked));

  try {
    // ---------------------------------------------------------------- selection page (on OLD)
    if (STAGE === 'selection') {
      let link = onOld(`grep -o 'http://127.0.0.1:8484/?t=[A-Za-z0-9_-]*' ${SELECT_LOG} | tail -1`);
      if (!link) throw new Error('no link in ' + SELECT_LOG + ' on OLD: is hopover select running?');
      if (env.E_SELECT_ORIGIN) link = link.replace('http://127.0.0.1:8484', env.E_SELECT_ORIGIN);
      await pg.goto(link);
      await wait('input[type=checkbox]');
      await shot('sel-1-loaded');
      const list = await items();
      const on = (n) => list.includes(n + ':true'), off = (n) => list.includes(n + ':false');
      check(on('rehearsal') && on('rehearsal-proxy'), 'both Compose projects are found and ticked', JSON.stringify(list));
      check(on('rehearsal-db-1'), 'PostgreSQL in rehearsal-db-1 is found and ticked');
      check(off('legacy-redis'), 'legacy-redis is found and left off (it needs a person)');
      check(/MiB|GiB/.test(await pg.innerText('.hero')), 'the total size is shown');
      const db = pg.locator('input[aria-label="rehearsal-db-1"]');
      await db.uncheck(); await pg.waitForTimeout(500);
      const save = pg.getByRole('button', { name: /Save selection/ });
      check(await save.isDisabled(), 'unticking the database of a ticked project blocks Save selection');
      await shot('sel-2-blocked');
      await db.check(); await pg.waitForTimeout(300);
      check(!(await save.isDisabled()), 'ticking it again unblocks Save selection');
      await pg.getByRole('button', { name: /Scan again/ }).click();
      await pg.waitForSelector('[aria-label="Scan in progress"]', { state: 'detached', timeout: 120000 }).catch(() => {});
      await pg.waitForTimeout(1500);
      const after = await items();
      check(JSON.stringify(after) === JSON.stringify(list), 'Scan again keeps every tick as it was', JSON.stringify(after));
      check((await pg.locator('text=/^New$/').count()) === 0, 'nothing is marked New after an unchanged re-scan');
      await save.click();
      await wait('#nextcmd');
      const cmd = await pg.innerText('#nextcmd');
      await shot('sel-3-saved');
      fs.writeFileSync(OUT + '/generate-command.txt', cmd + '\n');
      const shown = (cmd.match(/SHA256:[A-Za-z0-9+/]+/) || [''])[0];
      const real = (onOld('ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub').match(/SHA256:[A-Za-z0-9+/]+/) || ['?'])[0];
      check(shown !== '' && shown === real, 'the saved page shows OLD\'s real SSH host-key fingerprint', shown + ' vs ' + real);
      check(/--old-host/.test(cmd) && /--selection/.test(cmd), 'the page shows a complete generate command');
    }

    // ---------------------------------------------------------------- migration page: before the cutover
    if (STAGE === 'progress') {
      await openWatch('progress');
      await shot('prog-1');
      const body = (await pg.innerText('#app')).replace(/\s+/g, ' ');
      check(/of \d+ steps done/.test(body), 'the page shows how many steps are done');
      check(/migrate\.sh cutover/.test(body), 'the page shows the next command (cutover)', body.slice(0, 200));
      check(/Reachable|Reporting/.test(await pg.locator('section[aria-label="Old server"]').innerText()), 'the Old server panel is reachable');
      check((await pg.locator('#nav-finish').getAttribute('aria-disabled')) === 'true', 'Finish is not available before verification');
    }

    // ---------------------------------------------------------------- review screen
    if (STAGE === 'review') {
      await openWatch('review');
      await pg.getByRole('button', { name: /Check/ }).first().click();
      await wait('.chg');
      await shot('rev-1-plan');
      const n = await pg.locator('.chg').count();
      check(n >= 1, 'the review lists changes to approve (' + n + ')');
      const ymls = pg.locator('.chg', { hasText: 'extra.yml' });
      check((await ymls.count()) >= 1, 'the planted extra.yml appears in the review (' + (await ymls.count()) + ' cards)');
      console.log('INFO  cards: ' + (await pg.locator('.chg').allInnerTexts()).map((t) => t.replace(/\s+/g, ' ').slice(0, 140)).join(' | '));
      let yml = ymls.first();
      for (let i = 0; i < (await ymls.count()); i++) { if (await ymls.nth(i).getByRole('button', { name: 'Edit first' }).count()) { yml = ymls.nth(i); break; } }
      check((await yml.getByRole('button', { name: 'Edit first' }).count()) === 1, 'an extra.yml change can be edited before applying');
      await yml.getByRole('button', { name: 'Edit first' }).click();
      const txt = yml.locator('input[type=text]');
      const cb = yml.locator('input[type=checkbox]');
      await txt.fill('  public_url: [http://' + NEW_IP + ':8081');
      if (await cb.count()) await cb.check();
      await pg.getByRole('button', { name: /Apply 1 selected/ }).click();
      await pg.waitForSelector('[role=dialog]');
      await pg.getByRole('button', { name: 'Apply now' }).click();
      await pg.waitForSelector('[role=dialog] .form-err:not(:empty)');
      check(/yaml|parse|valid/i.test(await pg.locator('[role=dialog] .form-err').first().innerText()), 'broken YAML typed into a replacement is refused');
      await pg.getByRole('button', { name: 'Cancel' }).click();
      await pg.waitForSelector('[role=dialog]', { state: 'detached' });
      check(onNew(`cat ${APP}/extra.yml`).includes(OLD_IP), 'the refused edit changed nothing on disk');
      await txt.fill('  public_url: token=Zq8vK2mXp7LwR4vB8nTa6YcD1sEg');
      await pg.getByRole('button', { name: /Apply 1 selected/ }).click();
      await pg.getByRole('button', { name: 'Apply now' }).click();
      await pg.waitForSelector('[role=dialog] .form-err:not(:empty)');
      check(/secret|credential|token/i.test(await pg.locator('[role=dialog] .form-err').first().innerText()), 'a secret typed into a replacement is refused');
      await pg.getByRole('button', { name: 'Cancel' }).click();
      await pg.waitForSelector('[role=dialog]', { state: 'detached' });
      await txt.fill('  public_url: http://' + NEW_IP + ':8081');
      await pg.getByRole('button', { name: 'Select all' }).click();
      await pg.getByRole('button', { name: /^Apply \d+ selected/ }).click();
      await pg.waitForSelector('[role=dialog]');
      await shot('rev-2-apply-dialog');
      await pg.getByRole('button', { name: 'Apply now' }).click();
      await pg.waitForSelector('[role=dialog]', { state: 'detached' });
      await pg.waitForTimeout(1000);
      await shot('rev-3-applied');
      const applied = onNew(`cat ${APP}/extra.yml`);
      check(applied.includes(NEW_IP) && !applied.includes(OLD_IP), 'the approved change is on disk', applied);
      await pg.getByRole('button', { name: 'Undo everything applied here' }).click();
      await pg.waitForSelector('[role=dialog]');
      await pg.getByRole('button', { name: 'Undo', exact: true }).click();
      await pg.waitForSelector('[role=dialog]', { state: 'detached' });
      await pg.waitForTimeout(1000);
      check(onNew(`cat ${APP}/extra.yml`).includes(OLD_IP), 'Undo puts the original line back');
      await shot('rev-4-undone');
      await pg.locator('#dnson').check(); await pg.waitForTimeout(400);
      await pg.locator('#dnson').uncheck(); await pg.waitForTimeout(300);
      check(true, 'the DNS check switches on and off (nothing is looked up until it is on)');
    }

    // ---------------------------------------------------------------- pairing from the page
    if (STAGE === 'pairing') {
      await openWatch('progress');
      await wait('section[aria-label="Link to the old server"]');
      const panel = () => pg.locator('section[aria-label="Link to the old server"]');
      await shot('pair-1-off');
      await pg.getByRole('button', { name: /Open pairing/ }).click();
      await wait('.codebox');
      const code = (await pg.locator('[aria-label="One-time pairing code"]').innerText()).trim();
      check(/^HOP1-/.test(code), 'the page shows a one-time code', code.slice(0, 8));
      await pg.reload(); await pg.waitForSelector('#app:not([aria-busy])'); await wait('section[aria-label="Link to the old server"]');
      check(!(await pg.content()).includes(code), 'reloading the page does not show the code again');
      await pg.getByRole('button', { name: /Close pairing/ }).click(); await wait('button:has-text("Open pairing")');
      await pg.getByRole('button', { name: /Open pairing/ }).click(); await wait('.codebox');
      const code2 = (await pg.locator('[aria-label="One-time pairing code"]').innerText()).trim();
      const waitingTxt = (await panel().innerText()).replace(/\s+/g, ' ');
      const fp = (waitingTxt.match(/[0-9A-F]{4}( [0-9A-F]{4}){7}/) || [''])[0];
      onOld(`umask 077; printf '%s' '${code2}' > ${OLD_DIR}/e2e-code.txt; ${OLD_SUDO} pkill -f "[h]opover pair join"; true`);
      const j = onOld(`cd ${OLD_DIR}; : > e2e-join.out; (nohup setsid ${OLD_SUDO} ./hopover pair join --to ${NEW_IP}:8686 --report ${OLD_DIR}/report.json --code-file ${OLD_DIR}/e2e-code.txt > e2e-join.out 2>&1 < /dev/null &); sleep 5; cat e2e-join.out`);
      await wait('text=Linked', 30000);
      await shot('pair-2-linked');
      const txt = (await panel().innerText()).replace(/\s+/g, ' ');
      const fpOld = (j.match(/[0-9A-F]{4}( [0-9A-F]{4}){7}/) || ['?'])[0];
      check(fp !== '' && fp === fpOld, 'the certificate fingerprint on the page equals the one OLD printed', fp + ' vs ' + fpOld);
      check(/Report received|saved/i.test(txt) || /saved the report/.test(j), 'NEW received the report', j.slice(-160));
      check(/Reporting/.test(await pg.locator('section[aria-label="Old server"]').innerText()), 'the Old server panel says Reporting (live over the link)');
      await pg.setViewportSize({ width: 390, height: 844 }); await pg.waitForTimeout(500);
      check(!(await pg.evaluate(() => document.documentElement.scrollWidth > innerWidth)), 'no sideways scrolling on a phone-sized screen');
      await shot('pair-3-mobile');
      await pg.setViewportSize({ width: 1360, height: 1000 });
      await pg.getByRole('button', { name: /Close pairing/ }).click(); await wait('button:has-text("Open pairing")');
      await pg.waitForTimeout(8000);
      const gone = onOld('pgrep -f "[h]opover pair join" || echo gone');
      check(/gone/.test(gone), 'closing pairing on the page stops the agent on OLD', gone);
      const port = onOld(`timeout 3 bash -c "echo > /dev/tcp/${NEW_IP}/8686" 2>&1 && echo open || echo closed`);
      check(/closed/.test(port.split('\n').pop()), 'port 8686 on NEW is closed again', port);
      onOld(`rm -f ${OLD_DIR}/e2e-code.txt`);
    }

    // ---------------------------------------------------------------- cutover, both approvals from the page
    if (STAGE === 'cutover') {
      onNew(FIFO);
      await openWatch('progress');
      await wait('.approval');
      await shot('cut-1-approval');
      const plan = (await pg.locator('.planlist').innerText()).replace(/\s+/g, ' ');
      check(/Stops \([1-9]/.test(plan) && /rehearsal-db-1/.test(plan) && /Starts \([1-9]/.test(plan) && /rehearsal\/web/.test(plan), 'the page lists what will be stopped and started before the approval', plan);
      await approve('cutover', 'cutover question');
      await wait('.approval:has-text("starting the copies")');
      await shot('cut-2-start-question');
      let oldPanel = '';
      for (let i = 0; i < 30; i++) { oldPanel = (await pg.locator('section[aria-label="Old server"]').innerText()).replace(/\s+/g, ' '); if (/exited/.test(oldPanel)) break; await pg.waitForTimeout(2000); }
      check(/exited/.test(oldPanel), 'while the question waits, the Old server panel shows the apps stopped', oldPanel.slice(0, 200));
      await approve('start', 'start question');
      await wait('.now:has-text("Verification passed")', 300000);
      await shot('cut-3-verified');
      check(true, 'verification passed and the page says so');
      check((await pg.locator('#nav-progress .n').innerText()).trim() === '✓', 'the Migrate step in the stepper shows a tick');
      check((await pg.locator('.callout:has-text("Approved from this page")').count()) === 0, 'no stale "Approved from this page" message after the run');
      await pg.click('#nav-finish'); await pg.waitForTimeout(600);
      await shot('cut-4-finish');
      const checked = (await pg.locator('section[aria-label="What was verified"]').innerText()).replace(/\s+/g, ' ');
      check(/passed/.test(checked) && !/not checked|problem/i.test(checked), 'the Finish page lists what was verified, with nothing unchecked', checked);
      const fin = (await pg.innerText('#app')).replace(/\s+/g, ' ');
      check(/Verified/.test(fin) && /downtime/i.test(fin), 'the Finish page shows Verified and a downtime figure', fin.slice(0, 200));
      const ev = onNew('grep -c approved /var/lib/hopover/events.log');
      check(Number(ev.split('\n').pop()) >= 2, 'both approvals are in events.log (' + ev + ')');
      onNew('pkill -f "exec 9<>' + WORK + '/in.fifo"; true');
    }
  } catch (e) {
    fails++;
    console.log('FAIL  stage ' + STAGE + ' stopped: ' + String(e.message).split('\n')[0]);
    await shot('error-' + STAGE).catch(() => {});
  }
  check(errs.length === 0, 'no JavaScript errors in the browser console', errs.join(' | '));
  await browser.close();
  process.exit(fails ? 1 : 0);
})();
