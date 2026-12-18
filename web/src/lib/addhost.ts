// Add Host's commands (Q151, Q159, Q160): what enrolls a Host's Agent with its invite: install.sh (M6-01), deploy/compose.agent.yaml
// (M6-02) and the command line.

/** The image tag of this Control Plane's version: v0.2.0 → 0.2.0; a development build (no release tag) → latest. */
export function imageTag(version: string): string {
	const m = version.match(/^v(\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?)$/);
	return m ? m[1] : 'latest';
}

/** Where Add Host's commands have the Host keep a private CA's certificate (Q482), as omegacd host add says. */
export const agentCAFile = '/etc/omegacd/ca.pem';

/** The Agent's command line on the Host, as omegacd host add prints it; ca: OmegaCD's certificate is from a private
 * CA, whose certificate the Host keeps at agentCAFile (Q482). */
export function agentCommand(url: string, invite: string, ca = false): string {
	return `${ca ? `OMEGACD_AGENT_CA_FILE=${agentCAFile} ` : ''}OMEGACD_AGENT_CONTROL_PLANE=${url} OMEGACD_AGENT_INVITE=${invite} omegacd agent`;
}

/** What to do first on a private CA (Q482): copy ca.pem to the Host, where the tab's command reads it, and compare its
 * fingerprint; "" on a public CA (no fingerprint). */
export function caStep(fingerprint: string, tab: 'install' | 'docker' | 'cli'): string {
	if (!fingerprint) return '';
	const where = tab === 'docker' ? 'into the omegacd-agent folder the commands make, next to compose.agent.yaml' : `to ${agentCAFile}`;
	return `OmegaCD's certificate is from a private CA. First copy ca.pem from OmegaCD's folder on its machine ${where} on the Host, and check its SHA-256 fingerprint is ${fingerprint} (sha256sum ca.pem, or openssl x509 -noout -fingerprint -sha256 -in ca.pem).`;
}

/** install.sh of this release in agent mode (Q268): systemd from the .deb, or a container, for whichever engine the
 * Host has; "" for a development build, which no release has. */
export function installAgent(url: string, invite: string, version: string, ca = false): string {
	const tag = imageTag(version);
	if (tag === 'latest') return '';
	return `curl -fsSL https://github.com/obleey/omegacd/releases/download/v${tag}/install.sh | OMEGACD_MODE=agent ${ca ? `OMEGACD_AGENT_CA_FILE=${agentCAFile} ` : ''}OMEGACD_AGENT_CONTROL_PLANE=${url} OMEGACD_AGENT_INVITE=${invite} sh`;
}

/** What installAgent's command asks on the Host (Q366): the UI can't tell the Host's OS, so it says which to pick. */
export const installAsks =
	'It asks how to install the Agent: systemd (the default where apt is, on Debian and Ubuntu: the .deb\'s service, ' +
	'started at boot) or container (anywhere else); and for sudo where it needs root.';

/** The Agent in a container with deploy/compose.agent.yaml (M6-02, Q238, Q397): the file of this version; omegacd.yaml
 * with the address and the invite, 0640 for the container joining its group (Q389, Q391); and a .env with Compose's
 * variables, the engine socket's group among them, which only the Host knows. Never root (Q236); a rootless engine
 * takes the lines the file's comment gives (Q240). */
export function composeAgent(url: string, invite: string, version: string, ca = false): string {
	const tag = imageTag(version);
	const ref = tag === 'latest' ? 'main' : `v${tag}`;
	const raw = `https://raw.githubusercontent.com/obleey/omegacd/${ref}/deploy`;
	return [
		'mkdir -p omegacd-agent && cd omegacd-agent',
		`curl -fsSLO ${raw}/compose.agent.yaml`,
		...(ca ? [`curl -fsSLO ${raw}/compose.agent-ca.yaml`] : []),
		"(umask 077; printf 'agent:\\n  controlPlane: %s\\n  invite: %s\\n' \\",
		`  ${url} ${invite} > omegacd.yaml) && chmod 0640 omegacd.yaml`,
		'cat > .env <<EOF',
		`COMPOSE_FILE=compose.agent.yaml${ca ? ':compose.agent-ca.yaml' : ''}`,
		`OMEGACD_IMAGE=ghcr.io/obleey/omegacd:${tag}`,
		'OMEGACD_DOCKER_GID=$(stat -c %g /var/run/docker.sock)',
		'OMEGACD_CONFIG_GID=$(id -g)',
		'EOF',
		'docker compose up -d'
	].join('\n');
}

/** Why the Host may not reach url (Q403): a loopback address on another port than the Control Plane's own is a
 * tunnel or proxy on this browser's computer; an address other than the configured public one may be one too. "" when
 * neither. port: the Control Plane's listen port; publicURL: controlPlane.publicURL, "" when not set. */
export function reachWarning(url: string, port: string, publicURL: string): string {
	let u: URL;
	try {
		u = new URL(url);
	} catch {
		return ''; // httpWarning says it
	}
	const loopback = u.hostname === 'localhost' || u.hostname === '[::1]' || /^127\./.test(u.hostname);
	const p = u.port || (u.protocol === 'https:' ? '443' : '80');
	if (loopback && port && p !== port)
		return `The Host must reach this address: ${u.host} looks like a tunnel or proxy on your computer (OmegaCD listens on port ${port}).`;
	if (publicURL && u.origin !== new URL(publicURL).origin)
		return `The Host must reach this address; OmegaCD's public one is ${publicURL} (controlPlane.publicURL).`;
	return '';
}

/** Why an Agent would refuse url (Q95, Q160): it connects over https only, except to its own machine; "" when fine. */
export function httpWarning(url: string): string {
	let u: URL;
	try {
		u = new URL(url);
	} catch {
		return 'Not an address: give the one Agents reach OmegaCD at, e.g. https://omegacd.example.com';
	}
	if (u.protocol === 'https:') return '';
	const loopback = u.hostname === 'localhost' || u.hostname === '[::1]' || /^127\./.test(u.hostname);
	if (u.protocol === 'http:' && loopback) return '';
	return 'Agents connect over https only: open OmegaCD over https (behind a reverse proxy), or the Agent refuses this address.';
}
