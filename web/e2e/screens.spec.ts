// Every screen in every state (M8-01, Q510, Q517), checked for what it says; with OMEGACD_SCREENSHOTS=DIR each is shot
// light, dark and at a phone's width into DIR (Q518). Run by test/e2e/ui-screens.sh, which starts the Control Plane;
// this spec enrolls, locks and cuts its one Agent itself, so the states come in the order a user meets them.
import { execFileSync, spawn, type ChildProcess } from 'node:child_process';
import { appendFileSync, cpSync, openSync, readFileSync } from 'node:fs';
import { AxeBuilder } from '@axe-core/playwright';
import { expect, test, type APIRequestContext, type Page } from '@playwright/test';

const env = (k: string) => process.env[k] ?? '';
const auth = { Authorization: `Bearer ${env('OMEGACD_TOKEN')}` };
const T = env('T');

test.use({ reducedMotion: 'reduce', actionTimeout: 30_000 }); // shots without half-finished animations; a missing button fails in 30 s, not at the test's end

/** axe on the page as it is: every serious or critical violation fails the walk, which goes on to list them all (Q520). */
async function accessible(page: Page, where: string) {
	// target-size (WCAG 2.2: 24 px) is off by default (Q521)
	const { violations } = await new AxeBuilder({ page }).options({ rules: { 'target-size': { enabled: true } } }).analyze();
	const bad = violations
		.filter((v) => v.impact === 'serious' || v.impact === 'critical' || v.id === 'heading-order') // heading order is moderate, kept too (Q521)
		.map((v) => `${v.id}: ${v.nodes.slice(0, 3).map((n) => n.target.join(' ')).join(', ')}${v.nodes.length > 3 ? ` (+${v.nodes.length - 3})` : ''}`);
	expect.soft(bad, `accessibility of ${where}`).toEqual([]);
}

/** Checks the page as it is with axe, light and dark at the desktop size, then light at a phone's width; with
 * OMEGACD_SCREENSHOTS each one is shot too. */
async function shot(page: Page, name: string) {
	const dir = env('OMEGACD_SCREENSHOTS');
	const root = (theme: string) => page.evaluate((t) => document.documentElement.setAttribute('data-theme', t), theme);
	await root('latte');
	await accessible(page, `${name}, light`);
	if (dir) await page.screenshot({ path: `${dir}/${name}-light.png`, fullPage: true });
	await root('mocha');
	await accessible(page, `${name}, dark`);
	if (dir) await page.screenshot({ path: `${dir}/${name}-dark.png`, fullPage: true });
	await root('latte');
	const size = page.viewportSize()!;
	await page.setViewportSize({ width: 390, height: 844 });
	await accessible(page, `${name}, phone`);
	if (dir) await page.screenshot({ path: `${dir}/${name}-phone.png`, fullPage: true });
	await page.setViewportSize(size);
	await page.evaluate(() => document.documentElement.removeAttribute('data-theme'));
}

/** Holds every request to url until check has run: the page as it is while that loads. */
async function whileLoading(page: Page, url: string, check: () => Promise<void>) {
	let release = () => {};
	const held = new Promise<void>((r) => (release = r));
	await page.route(url, async (r) => {
		await held;
		await r.continue().catch(() => {}); // the page may have moved on, cancelling it
	});
	try {
		await check();
	} finally {
		release();
		await page.unroute(url);
	}
}

const cli = (...args: string[]) => execFileSync(env('BIN'), args, { encoding: 'utf8' });

/** Starts an Agent with its own home (its key and state), logging to $T/NAME.log; ui-screens.sh kills it at the end. */
function agent(name: string, home: string, invite?: string): ChildProcess {
	const log = openSync(`${T}/${name}.log`, 'a');
	const p = spawn(env('BIN'), ['agent'], {
		env: {
			PATH: env('PATH'),
			HOME: home,
			XDG_RUNTIME_DIR: `${home}/run`,
			OMEGACD_AGENT_CONTROL_PLANE: env('OMEGACD_SERVER'),
			...(invite ? { OMEGACD_AGENT_INVITE: invite } : {}),
			...(env('DOCKER_HOST') ? { DOCKER_HOST: env('DOCKER_HOST') } : {}),
			...(env('GOCOVERDIR') ? { GOCOVERDIR: env('GOCOVERDIR') } : {})
		},
		stdio: ['ignore', log, log]
	});
	appendFileSync(`${T}/pids`, `${p.pid}\n`);
	return p;
}
const logOf = (name: string) => {
	try {
		return readFileSync(`${T}/${name}.log`, 'utf8');
	} catch {
		return '';
	}
};
const logHas = (name: string, text: string) => expect.poll(() => logOf(name).includes(text), { timeout: 60_000 }).toBe(true);

type Host = { name: string; status: { connected: boolean } };
const connected = async (request: APIRequestContext) =>
	((await (await request.get('/api/settings/hosts', { headers: auth })).json()) as Host[]).find((h) => h.name === 'edge')?.status.connected;

/** A tile's last Sync badge. */
const lastSync = (page: Page, app: string, phase: string) =>
	page.locator('article.tile', { has: page.getByRole('link', { name: app, exact: true }) }).locator(`[title="Last Sync Operation: ${phase}"]`);

test('every screen in every state', async ({ page, request }) => {
	test.setTimeout(600_000);
	const card = page.locator('article.card.host', { has: page.getByRole('heading', { name: 'edge' }) });

	// --- before anything: the login, a wrong password
	await page.goto('/login');
	await expect(page.getByRole('heading', { name: 'OmegaCD' })).toBeVisible();
	await shot(page, 'login');
	// a light-preferring browser without a theme set gets the very same Latte as data-theme="latte" (two copies in app.css)
	const tokens = () => page.evaluate(() => {
		const c = getComputedStyle(document.documentElement);
		return ['--red', '--yellow', '--green', '--blue', '--mauve', '--text', '--subtext0', '--overlay1', '--bg', '--card', '--text-darken', '--on-accent', '--green-text']
			.map((k) => `${k}=${c.getPropertyValue(k).trim()}`);
	});
	await page.emulateMedia({ colorScheme: 'light' });
	await page.evaluate(() => document.documentElement.removeAttribute('data-theme'));
	const preferred = await tokens();
	await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'latte'));
	expect(preferred).toEqual(await tokens());
	await page.evaluate(() => document.documentElement.removeAttribute('data-theme'));
	await page.emulateMedia({ colorScheme: null });
	// a focused field shows a ring a keyboard user can see: an outline, not a faint glow (Q521)
	await page.getByLabel('Username').focus();
	const ring = await page.getByLabel('Username').evaluate((e) => {
		const c = getComputedStyle(e);
		return { outlineStyle: c.outlineStyle, outlineWidth: c.outlineWidth };
	});
	expect(ring.outlineStyle).toBe('solid');
	expect(parseFloat(ring.outlineWidth)).toBeGreaterThanOrEqual(2);
	// on a phone a field's text is 16 px or more: iOS Safari zooms the page in on a smaller one and stays zoomed
	const atDesk = page.viewportSize()!;
	await page.setViewportSize({ width: 390, height: 844 });
	expect(parseFloat(await page.getByLabel('Username').evaluate((e) => getComputedStyle(e).fontSize))).toBeGreaterThanOrEqual(16);
	await page.setViewportSize(atDesk);
	// a larger default font in the browser makes the UI's text larger: the root follows it, it isn't fixed in px (WCAG 1.4.4)
	const cdp = await page.context().newCDPSession(page);
	await cdp.send('Page.setFontSizes', { fontSizes: { standard: 20 } });
	const rootPx = () => page.evaluate(() => parseFloat(getComputedStyle(document.documentElement).fontSize));
	expect(await rootPx()).toBe(17.5); // 87.5% of 20
	await cdp.send('Page.setFontSizes', { fontSizes: { standard: 16 } }); // Chromium's default
	expect(await rootPx()).toBe(14);
	// the phone's browser never inflates a paragraph's text on its own (iOS text autosizing made long descriptions
	// larger than short ones); only Safari on a phone autosizes, so this checks the rule is there, the phone walk the rest
	expect(await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue('text-size-adjust'))).toBe('100%');
	await page.getByLabel('Username').fill('admin');
	await page.getByLabel('Password').fill('not-the-password');
	await page.getByRole('button', { name: 'Log in' }).click();
	await expect(page.getByRole('alert')).toBeVisible();
	await shot(page, 'login-error');
	await page.waitForTimeout(2500); // the Control Plane's backoff after a failed login (1 s, then doubling)
	await page.getByLabel('Password').fill(env('ADMIN_PW'));
	await page.getByLabel('Password').press('Enter'); // by keyboard (Q521)

	// --- empty: no Hosts, no Applications
	await expect(page.getByText('No Applications yet')).toBeVisible();
	await shot(page, 'apps-empty');
	await page.goto('/hosts');
	await expect(page.getByText('No Hosts yet')).toBeVisible();
	await expect(page.locator('.empty').getByRole('button', { name: 'Add Host' })).toBeVisible(); // its own way out
	await shot(page, 'hosts-empty');
	await page.getByRole('button', { name: 'Add Host' }).first().click();
	await expect(page.getByRole('dialog')).toBeVisible();
	await shot(page, 'host-add');
	await page.keyboard.press('Escape');
	await page.goto('/apps/new');
	await expect(page.getByRole('heading', { name: 'New Application' })).toBeVisible();
	await shot(page, 'app-new-no-hosts');
	await page.getByRole('link', { name: 'Add a Host' }).click(); // not a dead end: the way to a Host, its dialog open
	await expect(page).toHaveURL(/\/hosts$/); // once: a reload doesn't open it again
	await expect(page.getByRole('dialog', { name: 'Add Host' })).toBeVisible();
	await page.keyboard.press('Escape');
	await page.goto('/settings');
	await expect(page.getByRole('heading', { name: 'Settings' })).toBeVisible();
	await expect(page.getByText('Private Git Repositories')).toBeVisible();
	// one spacing between every card's heading and what follows it (M8-04, found on 2026-11-22)
	const gaps = await page.locator('section.card > h2').evaluateAll((hs) =>
		hs.map((h) => Math.round(h.nextElementSibling!.getBoundingClientRect().top - h.getBoundingClientRect().bottom))
	);
	expect(new Set(gaps).size).toBe(1);
	expect(gaps[0]).toBeGreaterThanOrEqual(10);
	await shot(page, 'settings');

	// --- while things load: says so, never "none yet" before it knows (M8-01)
	await whileLoading(page, '**/api/settings/hosts', async () => {
		await page.goto('/hosts');
		await expect(page.getByLabel('Loading Hosts')).toBeVisible();
		expect(await page.getByText('No Hosts yet').count()).toBe(0);
		await shot(page, 'hosts-loading');
		await page.goto('/apps/new');
		await expect(page.getByText('Loading Hosts…')).toBeVisible();
		expect(await page.getByText('No Hosts yet').count()).toBe(0);
	});
	await whileLoading(page, '**/api/settings/encryption-keys', async () => {
		await page.goto('/settings');
		await expect(page.getByLabel('Loading Encryption keys')).toBeVisible();
		expect(await page.getByText('No keys:').count()).toBe(0);
		await shot(page, 'settings-loading');
	});

	// --- a Host: invited, its Agent waiting for approval, approved
	const invite = cli('host', 'add', 'edge').match(/omegacd-invite-[0-9a-f]+/)![0];
	await page.goto('/hosts');
	await expect(card.getByText('Invited')).toBeVisible();
	await shot(page, 'hosts-invited');
	const home = `${T}/edge`;
	let edge = agent('edge', home, invite);
	await logHas('edge', 'waiting for an admin to approve');
	await expect(card.getByRole('button', { name: 'Approve…' })).toBeVisible();
	// its footer on one row: Rotate key only once approved (it needs the Agent's key in use)
	const tops = await card.locator('footer button').evaluateAll((bs) => bs.map((b) => Math.round(b.getBoundingClientRect().top)));
	expect(new Set(tops).size).toBe(1);
	await shot(page, 'hosts-to-approve');
	await card.getByRole('button', { name: 'Approve…' }).click();
	await expect(page.getByRole('dialog')).toBeVisible();
	await shot(page, 'host-approve');
	await page.keyboard.press('Escape');
	cli('host', 'approve', 'edge', logOf('edge').match(/fingerprint=(SHA256:[A-Za-z0-9+/]+)/)![1]);
	await logHas('edge', 'connected to the Control Plane, approved');
	await expect(card.getByText('Approved')).toBeVisible();
	await expect(card.getByText('Online', { exact: true })).toBeVisible(); // a Host is Online or Offline (Q515)
	// an approved Host's footer on one row too, at the desktop sizes (1440: three cards a row, the narrowest)
	const before = page.viewportSize()!;
	await page.setViewportSize({ width: 1440, height: 900 });
	const approvedTops = await card.locator('footer button').evaluateAll((bs) => bs.map((b) => Math.round(b.getBoundingClientRect().top)));
	expect(new Set(approvedTops).size, JSON.stringify([await card.locator("footer button").evaluateAll((bs) => bs.map((b) => [b.textContent, Math.round(b.getBoundingClientRect().top), Math.round(b.getBoundingClientRect().width)])), await card.evaluate((c) => c.getBoundingClientRect().width)])).toBe(1);
	await page.setViewportSize(before);
	await expect(page.getByText('The machines your Applications run on, each with an Agent', { exact: false })).toBeVisible(); // Hosts, not servers; one line, as Applications' (M8-02)
	await expect(page.locator('.conn')).toHaveText('Live');
	// the version on one line, however long a development build's (the whole one in its tooltip)
	const version = page.locator('a.version');
	expect((await version.boundingBox())!.height).toBeLessThan(20);
	const full = ((await (await request.get('/api/version')).json()) as { version: string }).version;
	expect(await version.getAttribute('title')).toContain(full); // the whole one, however it's cut
	await shot(page, 'hosts');

	// --- Settings with an API token and a person's key: deleting either asks in the UI's own dialog (Q516)
	expect((await request.post('/api/settings/tokens', { headers: auth, data: { name: 'ci' } })).ok()).toBe(true);
	const recipient = cli('keygen', '--out', '-').match(/age1[a-z0-9]+/)![0];
	const putKey = await request.put('/api/settings/encryption-keys/miha', { headers: auth, data: { recipient, allHosts: true, hosts: [] } });
	expect(putKey.ok()).toBe(true);
	await page.goto('/settings');
	const keyRow = page.getByRole('row', { name: /miha/ });
	await keyRow.getByRole('button', { name: 'Delete' }).click(); // Delete, as for credentials and tokens
	await expect(page.getByRole('dialog', { name: 'Delete the key miha?' })).toContainText('omegacd secrets rekey');
	await shot(page, 'settings-key-delete');
	await page.getByRole('dialog').getByRole('button', { name: 'Cancel' }).click();
	await expect(keyRow).toBeVisible();
	const tokenRow = page.getByRole('row', { name: /\bci\b/ });
	await tokenRow.getByRole('button', { name: 'Delete' }).click();
	await page.getByRole('dialog', { name: 'Delete the token “ci”?' }).getByRole('button', { name: 'Delete' }).click();
	await expect(tokenRow).toHaveCount(0);

	// --- Applications: one synced, one failed
	for (const a of ['good', 'bad']) cli('app', 'create', a, '--repo', env('REPO'), '--path', a, '--host', 'edge');
	await page.goto('/');
	await expect(page.getByRole('link', { name: 'good', exact: true })).toBeVisible();
	await shot(page, 'apps-new');
	for (const a of ['good', 'bad']) expect((await request.post(`/api/apps/${a}/sync`, { headers: auth, data: {} })).ok()).toBe(true);
	await expect(lastSync(page, 'good', 'Succeeded')).toBeVisible();
	await expect(lastSync(page, 'bad', 'Failed')).toBeVisible();
	await shot(page, 'apps');
	// every Application is counted once in each filter group: a Health of Unknown too, apart from the Sync Status
	const sums = await page.locator('.summary [role=group]').evaluateAll((gs) =>
		gs.map((g) => [...g.querySelectorAll('.count')].reduce((s, c) => s + Number(c.textContent), 0))
	);
	expect(sums).toEqual([2, 2]);

	await page.goto('/apps/good');
	await expect(page.getByRole('heading', { name: 'good', exact: true })).toBeVisible();
	// the work dir's note apart from the path, so a long path never breaks it mid-word
	const note = page.getByText("(the Host's)", { exact: true });
	await expect(note).toBeVisible();
	expect((await note.boundingBox())!.height).toBeLessThan(24);
	// at a phone's width: the status panels one under another, all one width; every tab in view without scrolling
	const desktop = page.viewportSize()!;
	await page.setViewportSize({ width: 390, height: 844 });
	const lefts = await page.locator('.panels > *').evaluateAll((ps) => ps.map((p) => Math.round(p.getBoundingClientRect().left)));
	expect(new Set(lefts).size).toBe(1); // stacked, not two and one left over
	expect(await page.getByRole('tablist').evaluate((t) => t.scrollWidth <= t.clientWidth)).toBe(true);
	await page.setViewportSize(desktop);
	for (const tab of ['Resources', 'Diff', 'History', 'Logs']) {
		await page.getByRole('tab', { name: tab }).click();
		await expect(page.getByRole('tabpanel')).toBeVisible();
		await shot(page, `app-${tab.toLowerCase()}`);
		if (tab === 'History') {
			// a row's text in one size: the trigger stood out larger than the message and time beside it
			const row = page.getByRole('tabpanel').locator('tbody tr').first();
			await expect(row).toBeVisible();
			const sizes = await row.locator('td:not(.mono):not(.right):not(:has(.badge))')
				.evaluateAll((tds) => tds.filter((td) => td.textContent?.trim()).map((td) => getComputedStyle(td).fontSize));
			expect(new Set(sizes).size).toBe(1);
		}
	}
	// the log stream cut: a way to start it again
	await page.route('**/api/apps/good/logs/**', (r) => r.abort());
	await page.getByRole('tab', { name: 'Resources' }).click();
	await page.getByRole('tab', { name: 'Logs' }).click();
	await expect(page.getByRole('tabpanel').getByText('Disconnected')).toBeVisible();
	await shot(page, 'app-logs-disconnected');
	await page.unroute('**/api/apps/good/logs/**');
	const again = page.waitForRequest('**/api/apps/good/logs/**');
	await page.getByRole('tabpanel').getByRole('button', { name: 'Reconnect' }).click();
	await again; // the stream asked for again (a quiet container sends nothing to show it's back)
	await expect(page.getByRole('tabpanel').getByText('Disconnected')).toHaveCount(0);
	await page.getByRole('button', { name: 'Sync', exact: true }).click();
	await expect(page.getByRole('dialog').getByRole('button', { name: 'Sync', exact: true })).toBeVisible(); // not Synchronize
	await shot(page, 'app-sync');
	await page.keyboard.press('Escape');
	await page.getByRole('button', { name: 'Delete' }).click();
	await expect(page.getByRole('dialog').getByText('The Application is removed from OmegaCD.')).toBeVisible();
	await shot(page, 'app-delete');
	await page.keyboard.press('Escape');
	await page.goto('/apps/bad');
	await expect(page.getByText('Last Sync failed')).toBeVisible();
	await shot(page, 'app-failed');
	await page.goto('/apps/nope');
	await expect(page.getByText('Application not found')).toBeVisible();
	await shot(page, 'app-not-found');
	// a Child Application's settings come from Git: Edit says so where everyone reads it (Q522); faked, the spec has
	// no App of Apps
	const asChild = async (r: import('@playwright/test').Route) => {
		const res = await r.fetch();
		const body = await res.json();
		const mark = (a: { name: string; parent?: string }) => (a.name === 'good' ? { ...a, parent: 'platform' } : a);
		await r.fulfill({ response: res, json: Array.isArray(body) ? body.map(mark) : mark(body) });
	};
	await page.route(/\/api\/apps(\/good)?$/, asChild);
	await page.goto('/apps/good');
	const editBtn = page.getByRole('button', { name: 'Edit' });
	await expect(editBtn).toHaveAttribute('aria-disabled', 'true');
	await expect(editBtn).toHaveAccessibleDescription(/owned by Git/);
	await expect(page.getByText(/owned by Git/)).toBeVisible();
	await editBtn.focus();
	await page.keyboard.press('Enter'); // Playwright won't click an aria-disabled button; a keyboard still can
	expect(await editBtn.getAttribute('aria-expanded')).toBe('false'); // refused, not opened
	const delBtn = page.getByRole('button', { name: 'Delete' });
	await expect(delBtn).toHaveAttribute('aria-disabled', 'true');
	await expect(delBtn).toHaveAccessibleDescription(/owned by Git/);
	await delBtn.focus();
	await page.keyboard.press('Enter');
	expect(await page.getByRole('dialog').count()).toBe(0);
	await page.unroute(/\/api\/apps(\/good)?$/);

	// --- locked: a copy of the Agent's home connects with its key at the same time
	cpSync(home, `${T}/clone`, { recursive: true });
	const clone = agent('clone', `${T}/clone`);
	await logHas('clone', 'is locked');
	await page.goto('/hosts');
	await expect(card.getByText('Locked: two connections used its key at once.')).toBeVisible();
	// an Application's dot on its Host's card says its state in words too, not only in colour (Q521)
	await expect(card.getByRole('link', { name: /\bgood \(\w+, \w+\)$/ })).toBeVisible();
	await shot(page, 'hosts-locked');
	// Revoke is refused while Applications use the Host, saying why where a keyboard, a phone and a screen reader find
	// it, not in a tooltip (Q522)
	const revoke = card.getByRole('alert').getByRole('button', { name: 'Revoke' });
	await expect(revoke).toHaveAttribute('aria-disabled', 'true');
	await expect(revoke).toHaveAccessibleDescription(/Used by .*good/);
	await expect(card.getByText(/Used by .*good/)).toBeVisible();
	await revoke.focus();
	await expect(revoke).toBeFocused();
	await page.keyboard.press('Enter'); // focused above
	expect(await page.getByRole('dialog').count()).toBe(0); // refused, nothing asked
	await page.goto('/');
	await expect(page.getByRole('link', { name: 'good', exact: true })).toBeVisible();
	await expect(page.getByText('Host locked').first()).toBeVisible(); // why its Host is away, not just offline
	await shot(page, 'apps-host-locked');
	clone.kill();
	cli('host', 'unlock', 'edge');
	await expect.poll(() => connected(request), { timeout: 90_000 }).toBe(true);

	// --- offline: the Agent stopped; then a Sync waiting for it
	edge.kill();
	await expect.poll(() => connected(request)).toBe(false);
	await page.goto('/hosts');
	await expect(card.getByText('last seen')).toBeVisible();
	await expect(card.getByText('Offline', { exact: true })).toBeVisible();
	const rotate = card.getByRole('button', { name: 'Rotate key' });
	await expect(rotate).toHaveAttribute('aria-disabled', 'true');
	await expect(rotate).toHaveAccessibleDescription(/Agent must be connected/);
	await shot(page, 'hosts-offline');
	await page.goto('/');
	await expect(page.getByRole('link', { name: 'good', exact: true })).toBeVisible();
	await shot(page, 'apps-host-offline');
	await page.goto('/apps/good');
	await expect(page.getByRole('heading', { name: 'good', exact: true })).toBeVisible();
	await shot(page, 'app-host-offline');
	expect((await request.post('/api/apps/good/sync', { headers: auth, data: {} })).ok()).toBe(true);
	await page.goto('/');
	await expect(lastSync(page, 'good', 'Waiting')).toBeVisible();
	await expect(page.locator('article.tile', { has: page.getByRole('link', { name: 'good', exact: true }) }).getByText('Sync waiting')).toBeVisible();
	await shot(page, 'apps-sync-waiting');
	await page.goto('/apps/good');
	await expect(page.getByRole('region', { name: 'Last Sync' }).locator('[title="Last Sync Operation: Waiting"]')).toBeVisible();
	await shot(page, 'app-sync-waiting');
	cli('app', 'cancel', 'good');
	edge = agent('edge', home);
	await expect.poll(() => connected(request), { timeout: 90_000 }).toBe(true);

	// --- what a gate run can't make for real, faked (Q517): an Agent older than OmegaCD
	await page.route('**/api/settings/hosts', async (r) => {
		const res = await r.fetch();
		const hosts = (await res.json()) as { agent?: { outdated?: boolean } }[];
		for (const h of hosts) if (h.agent) h.agent.outdated = true;
		await r.fulfill({ response: res, json: hosts });
	});
	await page.goto('/hosts');
	await expect(card.getByText('Agent outdated')).toBeVisible();
	await shot(page, 'hosts-agent-outdated');
	await page.unroute('**/api/settings/hosts');
	// an invite that expired before an Agent used it (never made on the Control Plane)
	await page.route('**/api/settings/hosts/*/invite', (r) =>
		r.fulfill({ json: { invite: 'omegacd-invite-00', expiresAt: new Date(Date.now() - 60_000).toISOString() } })
	);
	await page.getByRole('button', { name: 'Add Host' }).first().click();
	await page.getByRole('textbox', { name: 'Name', exact: true }).fill('late');
	await page.getByRole('button', { name: 'Next' }).click();
	await expect(page.getByText('The invite expired before an Agent used it.')).toBeVisible();
	await shot(page, 'host-add-expired');
	await page.getByRole('button', { name: 'Close' }).click();
	await page.unroute('**/api/settings/hosts/*/invite');
	// a standalone Source Server that doesn't answer
	await page.route('**/api/settings/source', (r) =>
		r.fulfill({ json: { mode: 'standalone', url: 'https://source.example:9443', reachable: false, error: 'dial tcp: connection refused' } })
	);
	await page.goto('/settings');
	await expect(page.getByText('dial tcp: connection refused')).toBeVisible();
	await shot(page, 'settings-source-unreachable');
	await page.unroute('**/api/settings/source');

	// --- the live stream lost: the Reconnecting banner
	await page.route('**/api/events*', (r) => r.abort());
	await page.goto('/');
	await expect(page.getByText('Reconnecting to OmegaCD')).toBeVisible();
	await expect(page.locator('.conn')).toHaveText('Reconnecting'); // not Offline: that's a Host's (Q515)
	await shot(page, 'reconnecting');
	await page.unroute('**/api/events*');
	// a proxy's 502 while OmegaCD restarts closes the stream for good (EventSource gives up on an HTTP error) and
	// /auth/me fails too: the page keeps trying, and is Live again once OmegaCD answers. The page above leaves first:
	// its aborted stream's next try must not start the restart before the new page has its login.
	await page.goto('about:blank');
	let restarting = false;
	let meRefused = false;
	await page.route('**/api/events*', (r) => {
		restarting = true;
		return r.fulfill({ status: 502, body: 'Bad Gateway' });
	});
	await page.route('**/api/auth/me', (r) => {
		if (!restarting) return r.continue();
		meRefused = true;
		return r.fulfill({ status: 502, body: 'Bad Gateway' });
	});
	await page.goto('/');
	await expect(page.locator('.conn')).toHaveText('Reconnecting');
	await expect.poll(() => meRefused).toBe(true); // the page's check after the stream closed has failed too
	await page.waitForTimeout(200); // its 502 reached the page
	await page.unroute('**/api/events*');
	await page.unroute('**/api/auth/me');
	await expect(page.locator('.conn')).toHaveText('Live', { timeout: 15_000 });

	// --- what failed to load says so, with a way to try again
	const tryAgain = (route: string | RegExp, url: string, back: () => Promise<void>, name: string) => test.step(name, async () => {
		await page.route(route, (r) => r.fulfill({ status: 500, json: { error: 'the database is busy' } }));
		await page.goto(url);
		await expect(page.getByText('the database is busy')).toBeVisible();
		await shot(page, name);
		// a page that failed to load never claims there is nothing
		expect(await page.getByText(/^No (Applications|Hosts) yet$/).count()).toBe(0);
		await page.unroute(route);
		await page.getByRole('button', { name: 'Try again' }).click({ timeout: 30_000 });
		await expect(page.getByText('the database is busy')).toHaveCount(0);
		await back();
	});
	await tryAgain('**/api/auth/me', '/', () => expect(page.getByRole('link', { name: 'good', exact: true })).toBeVisible(), 'error-me');
	await tryAgain('**/api/apps', '/', () => expect(page.getByRole('link', { name: 'good', exact: true })).toBeVisible(), 'apps-error');
	// the Application page on its own: the list doesn't load either, so the page has nothing to show
	await tryAgain(/\/api\/apps(\/good)?$/, '/apps/good', () => expect(page.getByRole('heading', { name: 'good', exact: true })).toBeVisible(), 'app-error');
	await tryAgain('**/api/settings/hosts', '/hosts', () => expect(card).toBeVisible(), 'hosts-error');
	await tryAgain('**/api/settings/tokens', '/settings', () => expect(page.getByRole('heading', { name: 'API tokens' })).toBeVisible(), 'settings-error');
	// New Application whose Host list failed: it says so, never "No Hosts yet"
	await page.route('**/api/settings/hosts', (r) => r.fulfill({ status: 500, json: { error: 'the database is busy' } }));
	await page.goto('/apps/new');
	await expect(page.getByText("The Hosts didn't load: the database is busy")).toBeVisible();
	expect(await page.getByText('No Hosts yet').count()).toBe(0);
	await page.unroute('**/api/settings/hosts');

	// --- by keyboard alone (Q521): the skip link, an Application's tabs by arrows, Home and End, a dialog and back
	await page.goto('/');
	await expect(page.getByRole('link', { name: 'good', exact: true })).toBeVisible();
	await page.keyboard.press('Tab');
	const skip = page.getByRole('link', { name: 'Skip to content' });
	await expect(skip).toBeFocused();
	await page.keyboard.press('Enter');
	await expect(page.locator('main')).toBeFocused();
	// Tab until the element has focus, as a keyboard user does
	const tabTo = async (target: import('@playwright/test').Locator, key = 'Tab') => {
		for (let i = 0; i < 80 && !(await target.evaluate((e) => e === document.activeElement)); i++) await page.keyboard.press(key);
		await expect(target).toBeFocused();
	};
	await tabTo(page.getByRole('link', { name: 'good', exact: true }));
	await page.keyboard.press('Enter');
	await expect(page).toHaveURL(/\/apps\/good$/);
	const tab = (name: string) => page.getByRole('tab', { name });
	await tabTo(tab('Resources'));
	await page.keyboard.press('ArrowRight');
	await expect(tab('Diff')).toBeFocused();
	await expect(tab('Diff')).toHaveAttribute('aria-selected', 'true');
	await page.keyboard.press('End');
	await expect(tab('Logs')).toBeFocused();
	await expect(tab('Logs')).toHaveAttribute('aria-selected', 'true');
	await page.keyboard.press('Home');
	await expect(tab('Resources')).toBeFocused();
	await expect(tab('Resources')).toHaveAttribute('aria-selected', 'true');
	const sync = page.getByRole('button', { name: 'Sync', exact: true });
	await tabTo(sync, 'Shift+Tab'); // back: the header's actions come before the tabs
	await page.keyboard.press('Enter');
	await expect(page.getByRole('dialog')).toBeVisible();
	await page.keyboard.press('Escape');
	await expect(page.getByRole('dialog')).toHaveCount(0);
	await expect(sync).toBeFocused();
});
