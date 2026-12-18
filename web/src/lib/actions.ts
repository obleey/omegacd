// Application actions shared by tiles and list rows; failures surface as toasts.
import { api, enc, short, type AppView } from './api.ts';
import { live, note, putApp } from './live.svelte.ts';
import { startedSync } from './ownsyncs.ts';
import { toast, toastError } from './toast.svelte.ts';

/** Follow a Sync or Rollback this tab started: it toasts if it goes wrong (Q491). */
export function follow(name: string, r: { opID: number }) {
	const t = startedSync(r.opID, live.ops[name]);
	if (t) toast(t.tone, t.title, t.body, t.href);
}

export const syncApp = (name: string) =>
	api<{ opID: number }>('POST', `/apps/${enc(name)}/sync`)
		.then((r) => follow(name, r))
		.catch((e) => toastError(e, `Sync of ${name} failed to start`));

// A refresh usually takes a few milliseconds; keep the spinner up long enough to be seen.
const atLeast = <T>(ms: number, p: Promise<T>) => Promise.all([p, new Promise((r) => setTimeout(r, ms))]).then(([v]) => v);

export const refreshApp = (name: string) => {
	const before = live.apps[name];
	return atLeast(600, api<AppView>('POST', `/apps/${enc(name)}/refresh`))
		.then((after) => {
			putApp(after);
			// say what the refresh found, so a quiet refresh still gives an answer
			if (before?.targetSHA && after.targetSHA && after.targetSHA !== before.targetSHA)
				note(name, `New revision ${short(after.targetSHA)}`, 'blue');
			else if (before && after.syncStatus !== before.syncStatus) note(name, `Now ${after.syncStatus}`, after.syncStatus === 'Synced' ? 'green' : 'yellow');
			else note(name, after.syncStatus === 'Synced' ? 'Up to date' : `Still ${after.syncStatus}`, after.syncStatus === 'Synced' ? 'green' : 'yellow');
		})
		.catch((e) => toastError(e, `Refresh of ${name} failed`));
};
