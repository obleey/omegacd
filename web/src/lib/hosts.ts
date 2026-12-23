// Host cards (M5-02, Q37): what a Host's card says about it and its Agent.
import type { AgentConnection, AgentInfo, HostView } from './api.ts';
import type { Tone } from './status.ts';

/** Where the Host stands in enrollment: invited, enrolled awaiting approval, approved; locked or refused over it. */
export function hostState(h: HostView): 'Invited' | 'To approve' | 'Approved' | 'Locked' | 'Refused' {
	if (!h.fingerprint) return 'Invited';
	if (h.locked?.length) return 'Locked';
	if (h.agent?.refused) return 'Refused';
	return h.approved ? 'Approved' : 'To approve';
}

/** One color summarising a Host, worst signal first (its card's status bar), as an Application's tile has. */
export function hostTone(h: HostView): Tone {
	const state = hostState(h);
	if (state === 'Locked' || state === 'Refused') return 'red';
	if (state === 'Invited') return 'overlay';
	if (state === 'To approve') return 'yellow';
	if (!h.status.connected) return 'red';
	return h.agent?.outdated ? 'yellow' : 'green';
}

/** Online, or when its Agent was last connected: undefined for one never connected. */
export function lastSeen(h: HostView): string | undefined {
	if (h.status.connected) return 'online';
	return h.agent?.leftAt ?? h.agent?.seenAt;
}

/** "Docker 29.1 · rootless": the engine its Agent deploys with. */
export function engineLabel(a?: Pick<AgentInfo, 'engine' | 'engineVersion' | 'rootless'>): string {
	if (!a?.engine) return '—';
	const name = a.engine === 'podman' ? 'Podman' : 'Docker';
	return [`${name} ${a.engineVersion ?? ''}`.trim(), a.rootless ? 'rootless' : ''].filter(Boolean).join(' · ');
}

/** A locking connection's machine, to tell the Host's own Agent from a copy (Q377): "rw-host · Podman 4.9.3 · rootless
 * · linux/arm64 · /run/user/1000/omegacd"; "" for a lock recorded before Agents said it. */
export function lockFacts(c: AgentConnection): string {
	return [c.hostname, c.engine ? engineLabel(c) : '', c.os && `${c.os}/${c.arch ?? ''}`, c.workDir].filter(Boolean).join(' · ');
}

/** Why a Host's invite went unused: its Agent belongs to another OmegaCD (Q340), or its machine runs another Host's
 * Agent (Q383), which says it all. */
export const inviteRefusal = (refused: string) =>
	refused.includes('one Agent per machine') ? `Its Agent was refused: ${refused}` : `The Agent given this invite refused it: ${refused}`;

/** The allowlist editor's text as the API takes it: one address or CIDR per line (commas and spaces too). */
export const parseAllowlist = (text: string) => text.split(/[\s,]+/).filter(Boolean);

/** Why a Host's actions are refused, shown beside them (Q522): it is renamed (Git names it in its Applications, Q53)
 * or revoked only while no Application uses it, its key rotated only while its Agent is connected. */
export function hostRefusals(h: HostView): { inUse?: string; offline?: string } {
	return {
		inUse: h.apps.length ? `Used by ${h.apps.join(', ')}: Rename… and Revoke wait until they are deleted or moved to another Host.` : undefined,
		offline: h.approved && !h.status.connected ? 'Rotate key: its Agent must be connected.' : undefined
	};
}

/** A Host's Applications grouped by the App of Apps that declares them, those groups first, then the standalone ones
 * (no parent): "platform: blog counter …", "docs echo …". An App of Apps deploys nothing itself: it heads its group,
 * it isn't listed as running on the Host. */
export function groupByParent(apps: string[], parentOf: (app: string) => string | undefined): { parent?: string; apps: string[] }[] {
	const groups = new Map<string | undefined, string[]>();
	for (const a of apps) {
		const p = parentOf(a);
		groups.set(p, [...(groups.get(p) ?? []), a]);
	}
	const parents = [...groups.keys()].filter((p): p is string => !!p).sort();
	return [...parents.map((p) => ({ parent: p, apps: groups.get(p)! })), ...(groups.has(undefined) ? [{ apps: groups.get(undefined)! }] : [])];
}

/** A Host's work dir and the further roots its Agent allows: "/run/omegacd (also /srv/apps)" (Q57, Q212). */
export function workDirLabel(a?: AgentInfo): string {
	if (!a?.workDir) return '—';
	return a.workDirAllow?.length ? `${a.workDir} (also ${a.workDirAllow.join(', ')})` : a.workDir;
}

/** Why an Application's work dir can't be used on its Host, in the Agent's own words, or '' when it can or the Host
 * hasn't reported its roots yet (its Agent then decides at the Sync, Q211). */
export function workDirProblem(path: string, app: string, host: string, a?: AgentInfo): string {
	let p = path.trim();
	if (!p) return '';
	if (!p.startsWith('/') || p.split('/').includes('..') || p.replace(/\/+$/, '') === '') return 'An absolute path, not /.';
	p = p.replace(/\/+$/, '').replace(/\/{2,}/g, '/');
	if (!a?.workDir) return '';
	const roots = [a.workDir, ...(a.workDirAllow ?? [])];
	if (roots.some((r) => p === r || p.startsWith(r + '/'))) return '';
	return `Work dir ${p} of ${app || 'this Application'} is not under a root Host ${host}'s Agent allows (its own ${a.workDir}, and OMEGACD_AGENT_WORKDIR_ALLOW: ${a.workDirAllow?.join(',') || 'none'}): add it there, or change the Application's workDir.`;
}
