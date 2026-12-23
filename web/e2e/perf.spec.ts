// The UI under load (M8-03, Q527, Q528, Q532), run by test/e2e/load.sh with test/load's fleet running: each run is a
// fresh browser, logged in, loading Applications. It measures the first load's compressed bytes, the time until every
// tile is drawn (also at 4× CPU slowdown, a phone), an update's latency, from /flip to the tile showing it, while the
// fleet's other changes go on, and the time until every Host card is drawn. It prints the medians and holds the two
// ceilings that don't depend on the machine.
import { expect, test, type Browser } from '@playwright/test';

const hosts = Number(process.env.HOSTS);
const runs = process.env.OMEGACD_PERF === 'full' ? 5 : 3;
const median = (xs: number[]) => [...xs].sort((a, b) => a - b)[Math.floor(xs.length / 2)];

/** A fresh browser, logged in by the API so its first load of the UI is cold. */
async function fresh(browser: Browser) {
	const ctx = await browser.newContext();
	const login = await ctx.request.post('/api/auth/login', { data: { username: 'admin', password: process.env.ADMIN_PW } });
	expect(login.ok()).toBe(true);
	return ctx;
}

test('the UI under load', async ({ browser }) => {
	test.setTimeout(10 * 60_000);
	const js: number[] = [], bytes: number[] = [], drawn: number[] = [], slow: number[] = [], latency: number[] = [], hostsDrawn: number[] = [];
	for (let i = 0; i < runs; i++) {
		for (const rate of [1, 4]) {
			const ctx = await fresh(browser);
			const page = await ctx.newPage();
			const cdp = await ctx.newCDPSession(page);
			await cdp.send('Emulation.setCPUThrottlingRate', { rate });
			await page.goto('/');
			// every tile drawn: the time since navigation started, as the page measures it
			const ms = await page.waitForFunction((n) => document.querySelectorAll('article.tile').length >= n && performance.now(), hosts, { timeout: 120_000 });
			(rate === 1 ? drawn : slow).push(Math.round((await ms.jsonValue()) as number));
			if (rate === 1) {
				const sizes = await page.evaluate(() =>
					(performance.getEntriesByType('resource') as PerformanceResourceTiming[])
						.concat(performance.getEntriesByType('navigation') as PerformanceResourceTiming[])
						.filter((e) => !e.name.includes('/api/'))
						.map((e) => ({ js: e.name.endsWith('.js'), size: e.transferSize }))
				);
				js.push(sizes.filter((s) => s.js).reduce((n, s) => n + s.size, 0));
				bytes.push(sizes.reduce((n, s) => n + s.size, 0));
				// an update: a Health no tile has yet, on a different Application each run
				const app = `load-${String(i + 1).padStart(3, '0')}`;
				const badge = page.locator('article.tile', { has: page.getByRole('link', { name: app, exact: true }) }).locator('[title="Health Status: Degraded"]');
				expect(await badge.count()).toBe(0);
				const t0 = Date.now();
				expect((await ctx.request.post(`${process.env.LOAD_TRIGGER}/flip?app=${app}&health=Degraded`)).status()).toBe(204);
				await badge.waitFor({ timeout: 5000 });
				latency.push(Date.now() - t0);
				// the Hosts page: a card per Host (Q526)
				await page.goto('/hosts');
				const hms = await page.waitForFunction((n) => document.querySelectorAll('article.host').length >= n && performance.now(), hosts, { timeout: 120_000 });
				hostsDrawn.push(Math.round((await hms.jsonValue()) as number));
			}
			await ctx.close();
		}
	}
	const kb = (n: number) => `${(n / 1024).toFixed(1)} KB`;
	console.log(`[perf] ${hosts} Applications, median of ${runs}: first load ${kb(median(bytes))} (JS ${kb(median(js))}), ` +
		`every tile drawn ${median(drawn)} ms (4× slower CPU: ${median(slow)} ms), update latency ${median(latency)} ms, ` +
		`every Host card drawn ${median(hostsDrawn)} ms`);
	console.log(`[perf] runs: drawn ${drawn.join(' ')} · slow ${slow.join(' ')} · latency ${latency.join(' ')} · hosts ${hostsDrawn.join(' ')}`);
	// the two ceilings that hold on any machine (Q528)
	expect(median(js), 'the first load\'s JavaScript, compressed').toBeLessThan(80 * 1024);
	expect(median(latency), 'an update reaching its tile, ms').toBeLessThan(1000);
});

// Q529: a stream that fell behind gets one "resync" instead of what it missed, and the UI reloads its lists on it
test('a resync reloads the lists', async ({ browser }) => {
	const ctx = await fresh(browser);
	const page = await ctx.newPage();
	let send = () => {};
	const sent = new Promise<void>((r) => (send = r));
	// held until the page is drawn; no reconnect for 10 minutes, which would reload too
	await page.route('**/api/events', async (route) => {
		await sent;
		await route.fulfill({ contentType: 'text/event-stream', body: 'retry: 600000\n\nevent: resync\ndata: {"type":"resync"}\n\n' });
	});
	await page.goto('/');
	await expect(page.locator('article.tile')).toHaveCount(hosts);
	const reload = page.waitForRequest((r) => r.url().endsWith('/api/apps'), { timeout: 5000 });
	send();
	await reload;
	await ctx.close();
});
