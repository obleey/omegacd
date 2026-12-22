import { test } from 'node:test';
import assert from 'node:assert/strict';
import type { AppView, HostView } from './api.ts';
import { appBadges, hostBadges, isOffline, offlineNote, staleTitle, triggerLabel } from './badges.ts';

const host = (h: Partial<HostView>): HostView =>
	({ name: 'edge', createdAt: '', approved: true, fingerprint: 'SHA256:x', status: { name: 'edge', connected: true }, apps: [], ...h }) as HostView;
const agent = { version: 'v0.2.0', protocol: 1, seenAt: '2026-11-17T10:00:00Z', engine: 'podman', engineVersion: '5.4.2', rootless: true };
const app = (a: Partial<AppView>): AppView => ({ name: 'web', kind: 'compose', host: 'edge', rolledBack: false, ...a }) as AppView;
const texts = (bs: { text: string }[]) => bs.map((b) => b.text);

test('a connected Host shows its engine; the version and rootless in the tooltip', () => {
	const bs = hostBadges(host({ agent }));
	assert.deepEqual(texts(bs), ['Podman']);
	assert.equal(bs[0].title, 'Engine: Podman 5.4.2, rootless');
	assert.equal(hostBadges(host({ agent: { ...agent, engine: 'docker', rootless: false } }))[0].title, 'Engine: Docker 5.4.2');
});

test('offline (only once enrolled) and outdated, saying what to do', () => {
	const off = hostBadges(host({ agent: { ...agent, outdated: true }, status: { name: 'edge', connected: false } }));
	assert.deepEqual(texts(off), ['Podman', 'Host offline', 'Agent outdated']);
	assert.match(off[1].title, /edge is offline: its Applications keep running/);
	assert.match(off[2].title, /upgrade it on edge/);
	assert.deepEqual(hostBadges(host({ fingerprint: undefined, status: { name: 'edge', connected: false } })), []); // only invited
	assert.deepEqual(hostBadges(undefined), []);
});

test('locked, not merely offline: its Applications say why their Host is away, and what to do', () => {
	const c = { address: '127.0.0.1', since: '2026-12-21T19:00:00Z' } as NonNullable<HostView['locked']>[number];
	const locked = hostBadges(host({ agent, locked: [c, c], status: { name: 'edge', connected: false } }));
	assert.deepEqual(texts(locked), ['Podman', 'Host locked']);
	assert.match(locked[1].title, /Two connections used the key of edge: unlock or revoke it on Hosts/);
});

test("an Application adds rolled back on the Host and a Sync waiting to its Host's", () => {
	const h = host({ agent });
	const rolled = app({ rolledBack: true, lastOperation: { trigger: 'host-rollback', phase: 'Succeeded' } as AppView['lastOperation'] });
	assert.deepEqual(texts(appBadges(rolled, h)), ['Rolled back on the Host']); // the engine is text by the Host's name (Q181)
	const ui = app({ rolledBack: true, lastOperation: { trigger: 'rollback', phase: 'Succeeded' } as AppView['lastOperation'] });
	assert.deepEqual(texts(appBadges(ui, h)), ['Rolled back']); // through OmegaCD: not the Host's (Q224)
	assert.deepEqual(texts(appBadges(app({}), host({ agent, status: { name: 'edge', connected: false } }))), ['Host offline']);
	const queued = app({ lastOperation: { trigger: 'manual', phase: 'Waiting' } as AppView['lastOperation'] });
	assert.deepEqual(texts(appBadges(queued, undefined)), ['Sync waiting']); // the phase's name (Q515)
	assert.deepEqual(appBadges(app({ kind: 'apps' }), h), []);
});

test("the history names a rollback on the Host and the App of Apps' Syncs; the rest as they are", () => {
	assert.equal(triggerLabel('host-rollback'), 'rollback on the Host');
	assert.equal(triggerLabel('app-of-apps'), 'App of Apps');
	assert.equal(triggerLabel('manual'), 'manual');
});

test("offline: since when and as of when, in the viewer's format; nothing while online", () => {
	const when = (ts: string, what = 'datetime') => `${what}:${ts}`;
	const off = app({ hostOffline: true, hostOfflineSince: 'T1', stateAt: 'T0' });
	assert.equal(offlineNote(off, when), 'Host edge offline since datetime:T1; last known state from datetime:T0');
	assert.equal(staleTitle(off, when), 'As of time:T0: Host edge offline');
	assert.equal(offlineNote(app({ hostOffline: true }), when), 'Host edge offline');
	assert.equal(staleTitle(app({ hostOffline: true }), when), 'Host edge offline');
	assert.equal(offlineNote(app({}), when), undefined);
	assert.equal(staleTitle(app({}), when), undefined);
});

test("offline as the live Hosts say, before the app's view is recomputed", () => {
	const when = (ts: string) => ts;
	const gone = host({ status: { name: 'edge', connected: false }, agent: { ...agent, leftAt: 'T9' } });
	assert.equal(isOffline(app({}), gone), true);
	assert.equal(isOffline(app({}), host({})), false);
	assert.equal(isOffline(app({}), host({ fingerprint: undefined, status: { name: 'edge', connected: false } })), false); // only invited
	assert.equal(offlineNote(app({ stateAt: 'T0' }), when, gone), 'Host edge offline since T9; last known state from T0');
	assert.equal(staleTitle(app({}), when, gone), 'Host edge offline');
});

test('a rolled-back Application says so; a child, that its App of Apps skips it (Q224)', () => {
	const op = { trigger: 'rollback', phase: 'Succeeded', revision: 'a1b2c3d4e5' } as AppView['lastOperation'];
	const [b] = appBadges(app({ rolledBack: true, lastOperation: op }), undefined);
	assert.equal(b.text, 'Rolled back');
	assert.equal(b.title, 'Rolled back to a1b2c3d: Auto-Sync off; a Sync to the target Revision ends it');
	const [k] = appBadges(app({ rolledBack: true, parent: 'platform', lastOperation: op }), undefined);
	assert.equal(k.title, 'Rolled back to a1b2c3d: Auto-Sync off; its App of Apps platform skips it until you Sync it');
	assert.equal(appBadges(app({ rolledBack: true }), undefined)[0].title, 'Rolled back: Auto-Sync off; a Sync to the target Revision ends it');
});
