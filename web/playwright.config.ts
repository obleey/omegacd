import { defineConfig, devices } from '@playwright/test';

// Browser tests against a running OmegaCD (Q486): test/e2e/ui-toasts.sh and ui-screens.sh start it, set OMEGACD_SERVER
// and run their own spec.
export default defineConfig({
	testDir: 'e2e',
	timeout: 120_000,
	expect: { timeout: 30_000 },
	retries: 0,
	workers: 1,
	reporter: 'list',
	use: { baseURL: process.env.OMEGACD_SERVER, ...devices['Desktop Chrome'], trace: 'retain-on-failure' },
	outputDir: process.env.PLAYWRIGHT_OUTPUT ?? 'test-results'
});
