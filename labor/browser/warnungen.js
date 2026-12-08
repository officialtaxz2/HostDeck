// Regel der Warnungen (Matze, 08.12.2026) im Browser prüfen: Eine Warnung
// zählt bei ihrem Thema auf ihrem Server; Warnungen anderer Server zählen an
// der Server-Wahl, in der Serverliste und gruppiert in der Glocke, und ein
// Klick dort wechselt zum Server.
//   node labor/browser/warnungen.js [ordner-für-bilder]
// Braucht alt mit neu als Nebenserver (labor/LIESMICH.md, „Mehrere Server“)
// und je eine Warnung auf beiden. Im Labor etwa:
//   docker exec hostdecklab-neu docker run -d --name kaputt --restart no \
//     public.ecr.aws/docker/library/busybox:1.37 sh -c 'sleep 5; exit 3'
// (auf alt zeigt leer.beispiel.test ohnehin ins Leere). Ist ein dritter
// Server gekoppelt und gestoppt (docker stop hostdecklab-dritt), prüft es
// auch, dass seine Warnung beim Hauptserver zählt. Ausgang 1 bei einem
// Fehler.
'use strict';
const L = require('./lib');
const path = require('path');

const host = 'hostdeck.beispiel.test';
const out = process.argv[2];
const hot = w => w.stufe === 'err' || w.stufe === 'warn';

(async () => {
  let bad = 0;
  const check = (ok, what) => { console.log((ok ? 'ok     ' : 'FEHLER ') + what); if (!ok) bad++; };
  for (const [w, dark] of [[1440, true], [390, false]]) {
    const ctx = await L.context({ width: w, height: w > 500 ? 900 : 844, dark, scale: out ? 2 : 1 });
    // Ohne Wahl ist der Leitstand dunkel; hell wie in look.js setzen.
    await ctx.addInitScript(v => { try { localStorage.setItem('hostdeck-darstellung', v); } catch (e) { /* */ } }, JSON.stringify({ theme: dark ? 'dark' : 'light' }));
    await ctx.route('**/api/darstellung', r => r.request().method() === 'GET' ? r.fulfill({ contentType: 'application/json', body: '{"darstellung":null}' }) : r.fulfill({ contentType: 'application/json', body: '{}' }));
    await L.login(ctx, host, 'leitstand-alt');
    const servers = (await L.api(ctx, host, '/api/server')).data;
    const self = servers.selbst;
    const neu = (servers.server || []).find(x => x.name === 'neu');
    check(!!neu && neu.zustand === 'verbunden', w + ': neu ist gekoppelt und verbunden');
    const neuW = ((neu && neu.stand && neu.stand.warnungen) || []).filter(hot);
    const altW = ((servers.stand && servers.stand.warnungen) || []).filter(hot);
    check(neuW.length > 0 && altW.length > 0, w + ': Warnungen auf beiden Servern (alt ' + altW.length + ', neu ' + neuW.length + ')');
    check(neuW.every(x => x.thema), w + ': Kurzstand nennt das Thema jeder Warnung');
    // Nebenserver ohne Verbindung (etwa dritt gestoppt): Warnungen des
    // Hauptservers zum Thema Server, auch wenn du einen Nebenserver bedienst.
    const away = (servers.server || []).filter(x => x.zustand === 'nicht-erreichbar' || x.zustand === 'abgelehnt').map(x => x.name);
    const page = await ctx.newPage();
    const errs = [];
    page.on('pageerror', e => errs.push(String(e)));
    page.on('console', m => { if (m.type() === 'error') errs.push(m.text()); });
    const state = () => page.evaluate(() => {
      const n = s => { const m = /\d+/.exec(s || ''); return m ? Number(m[0]) : 0; };
      const nav = {};
      for (const a of document.querySelectorAll('#nav > div > a, #set > a')) {
        const c = a.querySelector('.ls-cnt.err, .ls-cnt.warn');
        if (c) nav[(a.getAttribute('href') || '').slice(2)] = n(c.textContent);
      }
      const pick = document.querySelector('#srv-btn .ls-srv-w');
      const bell = document.getElementById('bell-btn');
      return { nav, pick: pick ? n(pick.textContent) : 0, pickLabel: (document.getElementById('srv-btn') || {}).ariaLabel || '', bell: n(bell && bell.ariaLabel), hash: location.hash };
    });
    const sum = s => Object.values(s.nav).reduce((a, b) => a + b, 0);

    // Auf alt: neu zählt nur an der Server-Wahl, nicht in der Leiste.
    await L.goto(page, host, '#/lage', 6000);
    let s = await state();
    if (w > 500) {
      check(s.pick === neuW.length && /auf anderen Servern/.test(s.pickLabel), w + ': Server-Wahl auf alt zählt die ' + neuW.length + ' von neu (' + s.pick + ', „' + s.pickLabel + '“)');
      check((s.nav.server || 0) === away.length, w + ': Eintrag Server zählt nur Server ohne Verbindung (' + away.length + '), keine Warnungen von neu (' + JSON.stringify(s.nav) + ')');
      check(s.bell === sum(s) + s.pick, w + ': Glocke ' + s.bell + ' = Leiste ' + sum(s) + ' + andere Server ' + s.pick);
    }
    // Serverliste: je Zeile die Zahl des Servers.
    await L.goto(page, host, '#/server', 4000);
    const rows = await page.evaluate(() => Object.fromEntries([...document.querySelectorAll('.vb-t tbody tr')].map(tr => [
      (tr.querySelector('.rowlink') || {}).textContent, Number(((tr.querySelector('.vb-nmw .ls-cnt') || {}).textContent || '0').replace(/\D+/g, '') || 0)])));
    check(rows.neu === neuW.length, w + ': Zeile neu zeigt ' + neuW.length + ' (' + JSON.stringify(rows) + ')');
    check(rows[self] === altW.length + away.length, w + ': Zeile ' + self + ' zeigt ' + (altW.length + away.length) + ', samt Servern ohne Verbindung (' + rows[self] + ')');
    if (out) await page.screenshot({ path: path.join(out, 'serverliste-' + w + (dark ? '-dunkel' : '-hell') + '.png') });

    // Glocke: Gruppe je Server, Klick auf eine Warnung von neu wechselt.
    await L.goto(page, host, '#/lage', 3000);
    await page.click('#bell-btn');
    await L.sleep(400);
    const groups = await page.locator('#bell-menu .ls-bellm-g').allInnerTexts();
    check(groups.length >= 2 && groups.some(g => /neu/.test(g)) && /hier bedient/.test(groups[0]), w + ': Glocke gruppiert nach Server (' + groups.join(' | ').replace(/\s+/g, ' ') + ')');
    if (out) await page.screenshot({ path: path.join(out, 'glocke-alt-' + w + (dark ? '-dunkel' : '-hell') + '.png') });
    const item = page.locator('#bell-menu a[data-to="neu"]').first();
    check(await item.count() === 1, w + ': Warnung von neu in der Glocke mit Wechsel');
    const want = await item.getAttribute('href');
    await Promise.all([page.waitForEvent('load'), item.click()]);
    await L.sleep(5000);
    s = await state();
    check(s.hash === want, w + ': Klick wechselt zu neu und öffnet ' + want + ' (' + s.hash + ')');
    check(await page.evaluate(() => sessionStorage.getItem('hostdeck-server')) === 'neu', w + ': Leitstand bedient jetzt neu');

    // Auf neu: seine Warnungen in der Leiste, alt an der Server-Wahl.
    await L.goto(page, host, '#/lage', 6000);
    s = await state();
    const byTopic = {};
    for (const x of neuW) byTopic[x.thema] = (byTopic[x.thema] || 0) + 1;
    if (w > 500) {
      for (const [th, n] of Object.entries(byTopic)) check(s.nav[th] === n, w + ': auf neu zählt ' + th + ' ' + n + ' (' + JSON.stringify(s.nav) + ')');
      check(!s.nav.server, w + ': auf neu zählt Server keine Warnungen von alt');
      check(s.pick === altW.length + away.length, w + ': Server-Wahl auf neu zählt die ' + (altW.length + away.length) + ' von alt (' + s.pick + ')');
      check(s.bell === sum(s) + s.pick, w + ': Glocke ' + s.bell + ' = Leiste ' + sum(s) + ' + andere Server ' + s.pick);
      if (out) await page.screenshot({ path: path.join(out, 'neu-uebersicht-' + w + '-dunkel.png') });
      if (byTopic.projekte) {
        await L.goto(page, host, '#/projekte', 5000);
        // Kennt die Bestandsaufnahme den Container noch nicht, steht er im
        // Hinweis über der Tabelle statt als Zeile im Filter.
        const names = neuW.filter(x => x.thema === 'projekte').map(x => (x.schluessel || '').split(':')[1]).filter(Boolean);
        const dich = await page.locator('[data-pf="dich"] .n').innerText().catch(() => '');
        const note = await page.locator('.ls-note').allInnerTexts();
        const fresh = names.length && names.every(n => note.some(t => t.includes('noch nicht kennt') && t.includes(n)));
        check(Number(dich) > 0 || fresh, w + ': Projekte auf neu zeigt die Warnung (Filter „Braucht dich“ ' + (dich || '–') + (fresh ? ', Hinweis „noch nicht erfasst“: ' + names.join(', ') : '') + ')');
      }
    }
    await page.click('#bell-btn');
    await L.sleep(400);
    check(await page.locator('#bell-menu a[data-to=""]').count() > 0, w + ': Glocke auf neu führt Warnungen von alt mit Wechsel zurück');
    for (const n of away) {
      const t = await page.locator('#bell-menu a[data-to=""]').allInnerTexts();
      check(t.some(x => x.includes(n + ' antwortet nicht') || x.includes(n + ' lehnt')), w + ': auf neu steht „' + n + ' antwortet nicht“ bei alt in der Glocke');
    }
    if (out) await page.screenshot({ path: path.join(out, 'glocke-neu-' + w + (dark ? '-dunkel' : '-hell') + '.png') });
    // Zurück zu alt für den nächsten Durchgang.
    await Promise.all([page.waitForEvent('load'), page.locator('#bell-menu a[data-to=""]').first().click()]);
    await L.sleep(2000);
    check(!(await page.evaluate(() => sessionStorage.getItem('hostdeck-server'))), w + ': zurück auf alt');
    check(!errs.length, w + ': keine JS-Fehler ' + errs.join(' | '));
    await L.close(ctx);
  }
  console.log(bad ? bad + ' Fehler' : 'alles in Ordnung');
  process.exit(bad ? 1 : 0);
})().catch(e => { console.error(e); process.exit(1); });
