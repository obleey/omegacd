import { test } from 'node:test';
import assert from 'node:assert/strict';
import { agentCommand, composeAgent, httpWarning, imageTag, installAgent, installAsks, reachWarning } from './addhost.ts';

test('the image is this version, a development build the latest release', () => {
	assert.equal(imageTag('v0.2.0'), '0.2.0');
	assert.equal(imageTag('v0.2.0-rc.1'), '0.2.0-rc.1');
	assert.equal(imageTag('(devel)'), 'latest');
	assert.equal(imageTag('v0.2.0-3-gabc1234-dirty'), 'latest');
	assert.equal(imageTag(''), 'latest');
});

test('the commands carry the address and the invite', () => {
	assert.equal(
		agentCommand('https://cd.example.com', 'omegacd-invite-x'),
		'OMEGACD_AGENT_CONTROL_PLANE=https://cd.example.com OMEGACD_AGENT_INVITE=omegacd-invite-x omegacd agent'
	);
	const c = composeAgent('https://cd.example.com', 'omegacd-invite-x', 'v0.2.0');
	for (const want of [
		'curl -fsSLO https://raw.githubusercontent.com/obleey/omegacd/v0.2.0/deploy/compose.agent.yaml',
		'OMEGACD_IMAGE=ghcr.io/obleey/omegacd:0.2.0',
		"printf 'agent:\\n  controlPlane: %s\\n  invite: %s\\n'",
		'  https://cd.example.com omegacd-invite-x > omegacd.yaml) && chmod 0640 omegacd.yaml',
		'COMPOSE_FILE=compose.agent.yaml',
		'OMEGACD_DOCKER_GID=$(stat -c %g /var/run/docker.sock)',
		'OMEGACD_CONFIG_GID=$(id -g)',
		'docker compose up -d'
	])
		assert.ok(c.includes(want), want);
	assert.ok(!c.includes('ALLOW_ROOT'), 'never root (Q236)');
	assert.ok(!c.includes('OMEGACD_AGENT_INVITE'), 'the settings in omegacd.yaml, not .env (Q395)');
	assert.ok(composeAgent('http://127.0.0.1:8080', 'i', '(devel)').includes('/obleey/omegacd/main/deploy/compose.agent.yaml'), 'a development build: main');
});

test('install.sh is the release\'s, in agent mode; a development build has none', () => {
	assert.equal(
		installAgent('https://cd.example.com', 'omegacd-invite-x', 'v0.2.0-rc.1'),
		'curl -fsSL https://github.com/obleey/omegacd/releases/download/v0.2.0-rc.1/install.sh | OMEGACD_MODE=agent OMEGACD_AGENT_CONTROL_PLANE=https://cd.example.com OMEGACD_AGENT_INVITE=omegacd-invite-x sh'
	);
	assert.equal(installAgent('https://cd.example.com', 'i', '(devel)'), '');
});

test('Add Host says what install.sh asks: systemd where apt is, or container (Q366)', () => {
	for (const want of ['systemd (the default where apt is', 'container (anywhere else)', 'sudo'])
		assert.ok(installAsks.includes(want), want);
});

test('Agents connect over https, or plain http to their own machine', () => {
	assert.equal(httpWarning('https://cd.example.com'), '');
	assert.equal(httpWarning('http://localhost:8080'), '');
	assert.equal(httpWarning('http://127.0.0.1:8080'), '');
	assert.equal(httpWarning('http://[::1]:8080'), '');
	assert.match(httpWarning('http://cd.example.com'), /https only/);
	assert.match(httpWarning('not a url'), /Not an address/);
});

test('Add Host warns of an address the Host can\'t reach: a tunnel on this computer, not the public one (Q403)', () => {
	assert.match(reachWarning('http://localhost:8090', '8080', ''), /localhost:8090 looks like a tunnel or proxy on your computer/);
	assert.match(reachWarning('http://127.0.0.1:80', '8080', ''), /tunnel or proxy/);
	assert.equal(reachWarning('http://127.0.0.1:8080', '8080', ''), '', 'its own port: an Agent on its machine');
	assert.equal(reachWarning('http://localhost:8090', '', ''), '', 'the port unknown');
	assert.match(reachWarning('https://other.example.com', '8080', 'https://cd.example.com'), /public one is https:\/\/cd.example.com/);
	assert.equal(reachWarning('https://cd.example.com/', '8080', 'https://cd.example.com'), '');
	assert.equal(reachWarning('https://cd.example.com', '8080', ''), '');
	assert.equal(reachWarning('not a url', '8080', ''), '');
});
