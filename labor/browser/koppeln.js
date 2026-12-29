// Koppelt einen Labor-Server als Nebenserver an alt, wie ein Mensch im
// Browser (Server › Server hinzufügen › Mit Passwort).
//   node labor/browser/koppeln.js <neu|dritt> <ip> [ordner-für-bilder]
//   BENUTZER=debian … nach labor/ohne-root.sh (Server ohne root-Anmeldung)
'use strict';
const L = require('./lib');
const fs = require('fs');
const path = require('path');
const [name, ip, out] = process.argv.slice(2);
const user = process.env.BENUTZER || 'root';
const host = 'hostdeck.beispiel.test';
(async () => {
  if (!name || !ip) throw new Error('Aufruf: koppeln.js <name> <ip> [ordner]');
  const ctx = await L.context({ width: 1440, height: 900 });
  await L.login(ctx, host, 'leitstand-alt');
  const page = await ctx.newPage();
  const errs = [];
  page.on('pageerror', e => errs.push(String(e)));
  page.on('console', m => { if (m.type() === 'error') errs.push(m.text()); });
  await L.goto(page, host, '#/server/+', 2000);
  await page.fill('#vb-name', name);
  await page.fill('#vb-adresse', ip);
  await page.fill('#vb-user', user === 'root' ? '' : user);
  await page.fill('#vb-pw', fs.readFileSync(path.join(__dirname, '..', 'lauf', user + '-' + name), 'utf8').trim());
  await page.click('[data-fid="vb-pair"]');
  await page.waitForSelector('#gt-cf', { timeout: 5000 });
  await page.fill('#gt-cf', L.secret('leitstand-alt'));
  await page.click('.gt-dlg button[type="submit"]');
  for (let i = 0; i < 240; i++) {
    await page.waitForTimeout(1000);
    const q = await page.$('[data-fid="vb-a0"]');
    if (q && await q.isEnabled()) {
      console.log('Frage: ' + (await page.locator('.bk-q p').first().innerText()).replace(/\s+/g, ' '));
      await q.click();
    }
    const done = await page.$('.zg-done, .band.b-err, .band.b-warn');
    if (done && !(await page.$('.bk-q'))) {
      const t = await page.locator('.ls-sec').filter({ hasText: 'Kopplung' }).first().innerText().catch(() => '');
      if (!/läuft seit/.test(t)) { console.log('Ende: ' + t.slice(0, 1500).replace(/\s+/g, ' ')); break; }
    }
  }
  if (out) await page.screenshot({ path: path.join(out, 'koppeln-' + name + '.png'), fullPage: true });
  if (errs.length) console.log('JS-Fehler: ' + errs.join(' | '));
  await L.close(ctx);
})().catch(e => { console.error(String(e)); process.exit(1); });
