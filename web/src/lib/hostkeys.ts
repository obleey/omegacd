// Host Keys in the UI: shortened recipients and ready-to-paste .sops.yaml creation rules.
import type { EncryptionKey } from './api.ts';

export const shortKey = (r: string) => (r.length > 20 ? `${r.slice(0, 10)}…${r.slice(-6)}` : r);

/** The people's keys covering host (Q190): its secrets are encrypted for them besides its Host Key. */
export const peopleFor = (host: string, keys: EncryptionKey[]) =>
	keys.filter((k) => k.allHosts || k.hosts.includes(host)).map((k) => k.recipient);

/** The path_regex for the secret files of a Host's Applications in folders paths (Q367): one regex for all of them,
 * as omegacd secrets init writes for each; "" when it is every .sops. file (no Applications, or one at the root). */
export function pathRegex(paths: string[]): string {
	const dirs = [...new Set(paths.map((p) => p.replace(/^\/+|\/+$/g, '')))].sort();
	if (!dirs.length || dirs.some((d) => d === '' || d === '.')) return '';
	const q = dirs.map((d) => d.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'));
	return `^${q.length > 1 ? `(${q.join('|')})` : q[0]}/.*\\.sops\\.`;
}

/** One creation_rules entry per Host, marked as OmegaCD's so omegacd secrets rekey keeps it current (Q288), for the
 * secret files of its Applications, in folders paths. */
function rule(host: string, recipient: string, paths: string[], people: string[]): string {
	if (!recipient) return `  # Host ${host} has no Host Key yet: its Agent makes one when it enrolls\n`;
	const re = pathRegex(paths);
	const why = re
		? `  # Host ${host}: the files of its Applications; add the folders of Applications deployed to it later\n`
		: `  # Host ${host}: every .sops. file; narrow it to this Host's folders once several Hosts share the repository\n`;
	return why + `  # omegacd: Host ${host}\n` + `  - path_regex: ${re || '\\.sops\\.'}\n    age: ${[recipient, ...people].join(',')}\n`;
}

export function sopsYaml(hosts: { name: string; recipient: string; paths: string[] }[], keys: EncryptionKey[]): string {
	return 'creation_rules:\n' + hosts.map((h) => rule(h.name, h.recipient, h.paths, peopleFor(h.name, keys))).join('');
}
