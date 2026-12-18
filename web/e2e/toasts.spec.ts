// Toasts only for this tab's own actions, only when they go wrong (M8-07, Q446, Q491). Run by test/e2e/ui-toasts.sh.
import { execFileSync } from 'node:child_process';
import { expect, test, type APIRequestContext, type Page } from '@playwright/test';

const env = (k: string) => process.env[k] ?? '';
const auth = { Authorization: `Bearer ${env('OMEGACD_TOKEN')}` };

type Op = { id: number; phase: string };
const history = async (request: APIRequestContext, app: string) =>
	(await (await request.get(`/api/apps/${app}/history`, { headers: auth })).json()) as Op[];

/** Start a Sync as anyone else would (the CLI, a webhook, Auto-Sync): through the API, not this tab. */
async function syncElsewhere(request: APIRequestContext, app: string) {
	const r = await request.post(`/api/apps/${app}/sync`, { headers: auth, data: {} });
	expect(r.status()).toBe(202);
	return ((await r.json()) as { opID: number }).opID;
}

/** The tile's last Sync badge: the op event already ran its toast logic once it shows. */
const lastSync = (page: Page, app: string, phase: string) =>
	page.locator('article.tile', { has: page.getByRole('link', { name: app, exact: true }) }).locator(`[title="Last Sync Operation: ${phase}"]`);

test('toasts only for this tab’s own Syncs that go wrong', async ({ page, request }) => {
	// a toast is pushed by the same event handler that updates the tile, so once the tile shows an op, its toast (if
	// any) is already there: checked once, not awaited
	const toasts = page.locator('.toasts .toast');
	await page.goto('/login');
	await page.getByLabel('Username').fill('admin');
	await page.getByLabel('Password').fill(env('ADMIN_PW'));
	await page.getByRole('button', { name: 'Log in' }).click();
	await expect(page.getByRole('link', { name: 'good', exact: true })).toBeVisible();

	// Syncs started elsewhere never toast, failed or not
	await syncElsewhere(request, 'bad');
	await expect(lastSync(page, 'bad', 'Failed')).toBeVisible();
	await syncElsewhere(request, 'good');
	await expect(lastSync(page, 'good', 'Succeeded')).toBeVisible();
	expect(await toasts.allInnerTexts()).toEqual([]);

	// this tab's own Sync that fails toasts, with what went wrong
	await page.getByRole('button', { name: 'Sync bad' }).click();
	await expect(toasts).toHaveCount(1);
	await expect(toasts.first()).toContainText('Sync failed: bad');
	await toasts.first().getByRole('button', { name: 'Dismiss' }).click();
	await expect(toasts).toHaveCount(0);

	// its own Sync that succeeds doesn't: the tile says so
	execFileSync('sh', ['-c', `printf 'services:\\n  web:\\n    image: busybox:1.36\\n    command: ["sleep", "3600"]\\n' > bad/compose.yaml && git -c user.name=e2e -c user.email=e2e@local commit -qam fixed`], { cwd: env('REPO') });
	await request.post('/api/apps/bad/refresh', { headers: auth });
	await page.getByRole('button', { name: 'Sync bad' }).click();
	await expect(lastSync(page, 'bad', 'Succeeded')).toBeVisible();
	expect(await toasts.allInnerTexts()).toEqual([]);

	// a request the Control Plane refuses toasts: the repository is gone
	execFileSync('mv', [env('REPO'), `${env('REPO')}.gone`]);
	await page.getByRole('button', { name: 'Sync good' }).click();
	await expect(toasts).toHaveCount(1);
	await expect(toasts.first()).toContainText('Sync of good failed to start');
	await toasts.first().getByRole('button', { name: 'Dismiss' }).click();
	await expect(toasts).toHaveCount(0); // its fade-out done
	execFileSync('mv', [`${env('REPO')}.gone`, env('REPO')]);

	// its own Sync waiting for its Host toasts; another's waiting doesn't
	process.kill(Number(env('AGENT_PID')));
	const hosts = async () => (await (await request.get('/api/settings/hosts', { headers: auth })).json()) as { name: string; status: { connected: boolean } }[];
	await expect.poll(async () => (await hosts()).find((h) => h.name === 'edge')?.status.connected).toBe(false);
	await syncElsewhere(request, 'bad');
	await expect(lastSync(page, 'bad', 'Waiting')).toBeVisible();
	expect(await toasts.allInnerTexts()).toEqual([]);
	await page.getByRole('button', { name: 'Sync good' }).click();
	await expect(toasts).toHaveCount(1);
	await expect(toasts.first()).toContainText('Sync waiting for its Host: good');
	expect((await history(request, 'good'))[0].phase).toBe('Waiting');
});
