// Shared live state fed by one EventSource on /api/events.
import { get, type AppView, type HostView, type ProgressEvent, type SyncOperation } from './api.ts';
import { toast } from './toast.svelte.ts';
import { ownSync } from './ownsyncs.ts';
import { merge } from './merge.ts';

export const live = $state({
	me: null as { username: string; mustChangePassword: boolean } | null,
	apps: {} as Record<string, AppView>,
	loaded: false,
	/** every Host, kept current by "host" events (Q153) */
	hosts: {} as Record<string, HostView>,
	hostsLoaded: false,
	connected: false,
	/** newest op seen per Application, from "op" events */
	ops: {} as Record<string, SyncOperation>,
	/** progress lines per op ID, from "progress" events */
	progress: {} as Record<number, ProgressEvent[]>,
	/** a Sync that just finished, shown as ✓/✗ for a moment before the normal status */
	finished: {} as Record<string, 'Done' | 'Sync failed'>,
	/** a short note after Refresh: "Up to date", "New revision …" */
	notes: {} as Record<string, { text: string; tone: 'green' | 'yellow' | 'blue'; id: number }>
});

let noteSeq = 0;
/** Shows a transient note for an Application (cleared after ms unless replaced). */
export function note(app: string, text: string, tone: 'green' | 'yellow' | 'blue', ms = 2600) {
	const id = ++noteSeq;
	live.notes[app] = { text, tone, id };
	setTimeout(() => {
		if (live.notes[app]?.id === id) delete live.notes[app];
	}, ms);
}

// the names changed while a list was in flight, one set per list being fetched (Q535)
const inFlight = { apps: new Set<Set<string>>(), hosts: new Set<Set<string>>() };
// lists started and applied: an older one that comes back after a newer one was applied is dropped
const seq = { apps: { started: 0, applied: 0 }, hosts: { started: 0, applied: 0 } };

async function fetchList<T extends { name: string }>(kind: keyof typeof inFlight, path: string, current: () => Record<string, T>) {
	const names = new Set<string>();
	const n = ++seq[kind].started;
	inFlight[kind].add(names);
	try {
		const list = (await get<T[]>(path)) ?? [];
		if (n < seq[kind].applied) return current();
		seq[kind].applied = n;
		return merge(list, current(), names);
	} finally {
		inFlight[kind].delete(names);
	}
}

export async function loadApps() {
	live.apps = await fetchList('apps', '/apps', () => live.apps);
	live.loaded = true;
}

export async function loadHosts() {
	live.hosts = await fetchList('hosts', '/settings/hosts', () => live.hosts);
	live.hostsLoaded = true;
}

// every change to an entry goes through these, so a list in flight keeps it
function put<T>(kind: keyof typeof inFlight, name: string, v: T | undefined) {
	const list = (kind === 'apps' ? live.apps : live.hosts) as Record<string, T>;
	if (v === undefined) delete list[name];
	else list[name] = v;
	inFlight[kind].forEach((names) => names.add(name));
}

export function putApp(a: AppView) {
	put('apps', a.name, a);
}

export function dropApp(name: string) {
	put('apps', name, undefined);
}

let es: EventSource | null = null;
// Events sent while the stream was down are lost (OmegaCD restarted, network blip): resync on reconnect.
let openedBefore = false;
let watchingVisibility = false;
// the lists stay as they were: the banner says OmegaCD is unreachable, and the next reconnect or shown tab resyncs
const resync = () => {
	if (live.loaded) loadApps().catch(() => {}); // as above
	if (live.hostsLoaded) loadHosts().catch(() => {}); // as above
};

// Data is a domain.Event ({type, app, data}); tolerate a bare payload too.
function unwrap(raw: string): { app: string; data: unknown } {
	const v = JSON.parse(raw);
	if (v && typeof v === 'object' && 'type' in v && 'data' in v) return { app: v.app, data: v.data };
	return { app: '', data: v };
}

export function connectEvents() {
	if (es) return;
	es = new EventSource('/api/events', { withCredentials: true });
	es.onopen = () => {
		live.connected = true;
		if (openedBefore) resync();
		openedBefore = true;
	};
	if (!watchingVisibility) {
		watchingVisibility = true;
		// background tabs may sleep or drop events: catch up when the tab is shown again
		document.addEventListener('visibilitychange', () => {
			if (document.visibilityState === 'visible') resync();
		});
	}
	es.onerror = () => {
		live.connected = false;
		if (es?.readyState === EventSource.CLOSED) {
			// HTTP error (e.g. 401): get() redirects to /login on 401; anything else (a proxy's 502 while OmegaCD
			// restarts, OmegaCD unreachable) tries again, so the stream comes back with OmegaCD
			es = null;
			const again = () => setTimeout(connectEvents, 3000);
			get('/auth/me')
				.then(again)
				.catch((e: { status?: number }) => {
					if (e.status !== 401) again();
				});
		}
	};
	// the Control Plane dropped events this stream fell behind on (Q529)
	es.addEventListener('resync', resync);
	es.addEventListener('app', (e) => putApp(unwrap(e.data).data as AppView));
	es.addEventListener('app-deleted', (e) => {
		const { app, data } = unwrap(e.data);
		put('apps', typeof data === 'string' ? data : app, undefined);
	});
	es.addEventListener('host', (e) => {
		const h = unwrap(e.data).data as HostView;
		put('hosts', h.name, h);
	});
	es.addEventListener('host-deleted', (e) => put('hosts', unwrap(e.data).data as string, undefined));
	es.addEventListener('op', (e) => {
		const op = unwrap(e.data).data as SyncOperation;
		const prev = live.ops[op.app];
		if (prev?.id !== op.id || prev.phase !== op.phase) {
			const t = ownSync(op);
			if (t) toast(t.tone, t.title, t.body, t.href);
			if (op.phase === 'Succeeded' || op.phase === 'Failed') {
				live.finished[op.app] = op.phase === 'Failed' ? 'Sync failed' : 'Done';
				setTimeout(() => delete live.finished[op.app], 1600);
			}
		}
		live.ops[op.app] = op;
		const a = live.apps[op.app];
		if (a) a.lastOperation = op;
	});
	es.addEventListener('progress', (e) => {
		const p = unwrap(e.data).data as ProgressEvent;
		live.progress[p.opID] ??= [];
		const list = live.progress[p.opID]; // read back: the stored value is the reactive proxy
		// keep one line per resource, latest status wins
		const i = list.findIndex((x) => x.resource === p.resource);
		if (i >= 0) list[i] = p;
		else list.push(p);
	});
}

export function disconnectEvents() {
	es?.close();
	es = null;
	live.connected = false;
}
