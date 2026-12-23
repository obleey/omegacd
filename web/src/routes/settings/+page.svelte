<script lang="ts">
	import { onMount } from 'svelte';
	import { api, ago, enc, errMsg, get, type APIToken, type EncryptionKey, type HostView, type RegistryCredential, type RepoCredential, type SourceStatus } from '#lib/api.ts';
	import { shortKey } from '#lib/hostkeys.ts';
	import { bytes } from '#lib/size.ts';
	import { type DateFormat, dateFormats, formatDate } from '#lib/datetime.ts';
	import { display, setDateFormat } from '#lib/display.svelte.ts';
	import Icon from '#lib/Icon.svelte';
	import LoadError from '#lib/LoadError.svelte';
	import Dialog from '#lib/Dialog.svelte';
	import { toastError } from '#lib/toast.svelte.ts';

	let repos = $state<RepoCredential[]>([]);
	let regs = $state<RegistryCredential[]>([]);
	let tokens = $state<APIToken[]>([]);
	let keys = $state<EncryptionKey[]>([]);
	let hostNames = $state<string[]>([]);
	let source = $state<SourceStatus | null>(null);
	let sourceBusy = $state(false);
	async function loadSource() {
		sourceBusy = true;
		try {
			source = await get<SourceStatus>('/settings/source');
		} catch (e) {
			toastError(e, 'Loading the Source Server failed');
		} finally {
			sourceBusy = false;
		}
	}
	let error = $state('');
	let loaded = $state(false); // the lists below: none shown as empty before they are known

	// Forms: id 0 = create. Secret fields are write-only; empty keeps the stored value on edit.
	const blankRepo = () => ({ id: 0, urlPrefix: '', username: '', password: '', sshPrivateKey: '' });
	const blankReg = () => ({ id: 0, registry: '', username: '', password: '' });
	let repoForm = $state(blankRepo());
	let regForm = $state(blankReg());
	// a person's public key (Q189, Q292): editing keeps its name, the key and the Hosts it covers change
	const blankKey = () => ({ editing: false, name: '', recipient: '', allHosts: true, hosts: [] as string[] });
	let keyForm = $state(blankKey());
	let tokenName = $state('');
	let newToken = $state('');
	let copied = $state(false);

	async function load() {
		try {
			[repos, regs, tokens, keys] = await Promise.all([
				get<RepoCredential[]>('/settings/repo-credentials'),
				get<RegistryCredential[]>('/settings/registry-credentials'),
				get<APIToken[]>('/settings/tokens'),
				get<EncryptionKey[]>('/settings/encryption-keys')
			]).then((r) => r.map((x) => x ?? []) as [RepoCredential[], RegistryCredential[], APIToken[], EncryptionKey[]]);
			hostNames = ((await get<HostView[]>('/settings/hosts')) ?? []).map((h) => h.name).sort();
			loaded = true;
		} catch (e) {
			error = errMsg(e);
		}
	}
	onMount(() => {
		load();
		loadSource();
	});

	async function run(fn: () => Promise<unknown>) {
		error = '';
		try {
			await fn();
			await load();
			return true;
		} catch (e) {
			toastError(e);
			return false;
		}
	}

	const save = (kind: string, f: { id: number }) =>
		f.id ? api('PUT', `/settings/${kind}/${f.id}`, f) : api('POST', `/settings/${kind}`, f);

	async function saveRepo(e: SubmitEvent) {
		e.preventDefault();
		if (await run(() => save('repo-credentials', repoForm))) repoForm = blankRepo();
	}
	async function saveReg(e: SubmitEvent) {
		e.preventDefault();
		if (await run(() => save('registry-credentials', regForm))) regForm = blankReg();
	}
	// Deleting a credential, key or token asks first, in the UI's own dialog (Q516).
	let asking = $state<{ title: string; body?: string; go: () => void } | null>(null);
	let askOpen = $state(false);
	function ask(title: string, go: () => void, body?: string) {
		asking = { title, body, go };
		askOpen = true;
	}
	function del(kind: string, id: number, what: string) {
		ask(`Delete ${what}?`, () => run(() => api('DELETE', `/settings/${kind}/${id}`)));
	}
	async function saveKey(e: SubmitEvent) {
		e.preventDefault();
		const k = keyForm;
		const body = { recipient: k.recipient.trim(), allHosts: k.allHosts, hosts: k.allHosts ? [] : k.hosts };
		if (await run(() => api('PUT', `/settings/encryption-keys/${enc(k.name.trim())}`, body))) keyForm = blankKey();
	}
	function delKey(k: EncryptionKey) {
		ask(
			`Delete the key ${k.name}?`,
			() => run(() => api('DELETE', `/settings/encryption-keys/${enc(k.name)}`)),
			'Files stay encrypted for it until omegacd secrets rekey in each repository, and old commits stay readable to it: change the values of the secrets it could read.'
		);
	}
	const covers = (k: EncryptionKey) => (k.allHosts ? 'All Hosts' : k.hosts.join(', ') || 'No Host');

	async function createToken(e: SubmitEvent) {
		e.preventDefault();
		copied = false;
		await run(async () => {
			const r = await api<{ token: APIToken; plaintext: string }>('POST', '/settings/tokens', { name: tokenName });
			newToken = r.plaintext;
			tokenName = '';
		});
	}
	async function copy() {
		await navigator.clipboard.writeText(newToken);
		copied = true;
	}

</script>

{#snippet loading(what: string)}<p class="muted small" role="status" aria-busy="true" aria-label="Loading {what}"><span class="skel" style="display: block; height: 2.2rem"></span></p>{/snippet}

<svelte:head><title>Settings · OmegaCD</title></svelte:head>

<h1>Settings</h1>
<p class="muted small sub">How this browser shows OmegaCD, and the credentials and API tokens every Application uses. Hosts have their own page: <a href="/hosts">Hosts</a>.</p>
{#if error}<LoadError message={error} retry={() => ((error = ''), load())} />{/if}

<section class="card">
	<h2><span class="hicon"><Icon name="clock" size={17} /></span>Display <span class="muted small">— in this browser only</span></h2>
	<div class="field">
		<label for="datefmt">Date and time format</label>
		<select id="datefmt" class="narrow" value={display.dateFormat} onchange={(e) => setDateFormat(e.currentTarget.value as DateFormat)}>
			{#each Object.entries(dateFormats) as [f, label] (f)}
				<option value={f}>{label} — {formatDate(Date.now(), f as DateFormat)}</option>
			{/each}
		</select>
	</div>
</section>

<section class="card">
	<h2><span class="hicon"><Icon name="branch" size={17} /></span>Source Server <span class="muted small">— reads Git and renders, with the credentials below</span></h2>
	{#if source}
		<dl class="src">
			<dt>Runs</dt>
			<dd>{source.mode === 'in-process' ? 'in-process, inside OmegaCD' : 'standalone'}{#if source.url}{' at '}<code>{source.url}</code>{/if}</dd>
			<dt>Reachable</dt>
			<dd>{#if source.reachable}<span class="ok">yes</span>, answered in {source.latencyMs} ms{:else}<span class="bad">no</span>: {source.error}{/if}</dd>
			{#if source.reachable}
				<dt>Version</dt>
				<dd>{source.version || 'unknown (an older Source Server)'}</dd>
				<dt>Repository cache</dt>
				<dd>{source.repositories} Repositor{source.repositories === 1 ? 'y' : 'ies'}, {bytes(source.repoCacheBytes)}</dd>
				<dt>Blob cache</dt>
				<dd>{bytes(source.blobCacheBytes)}</dd>
			{/if}
		</dl>
		{#if source.warning}<p class="warn small" role="alert"><Icon name="alert" size={14} />{source.warning}</p>{/if}
	{:else}
		<p class="muted small" role="status">Loading…</p>
	{/if}
	<div class="row"><button class="sm" onclick={loadSource} disabled={sourceBusy}><Icon name="refresh" size={14} spin={sourceBusy} />Refresh</button></div>
</section>

<section class="card">
	<h2><span class="hicon"><Icon name="folder" size={17} /></span>Repository credentials <span class="muted small">— for reading Git repositories</span></h2>
	<p class="muted small">Private Git Repositories (e.g. <code>https://github.com/you/</code> + a token with read access). Used for every Repository whose URL starts with the prefix. Secrets are stored encrypted and never shown.</p>
	{#if !loaded && !error}{@render loading('Repository credentials')}{:else if repos.length}
		<div class="scroll-x"><table>
			<thead><tr><th>URL prefix</th><th>Username</th><th>Password / token</th><th>SSH key</th><th>Used by</th><th><span class="sr-only">Actions</span></th></tr></thead>
			<tbody>
				{#each repos as c (c.id)}
					<tr>
						<td class="mono">{c.urlPrefix}</td>
						<td>{c.username || '—'}</td>
						<td>{c.hasPassword ? 'set' : 'not set'}</td>
						<td>{c.hasSSHKey ? 'set' : 'not set'}</td>
						<td>{c.usedBy?.join(', ') || '—'}</td>
						<td class="right">
							<button onclick={() => (repoForm = { ...blankRepo(), id: c.id, urlPrefix: c.urlPrefix, username: c.username ?? '' })}>Edit</button>
							<button class="danger" onclick={() => del('repo-credentials', c.id, c.urlPrefix)}>Delete</button>
						</td>
					</tr>
				{/each}
			</tbody>
		</table></div>
	{/if}
	<form onsubmit={saveRepo}>
		<h3>{repoForm.id ? 'Edit credential' : 'Add credential'}</h3>
		<div class="grid">
			<div class="field">
				<label for="rc-url">URL prefix</label>
				<input id="rc-url" bind:value={repoForm.urlPrefix} required placeholder="https://github.com/org/" autocomplete="off" />
			</div>
			<div class="field">
				<label for="rc-user">Username</label>
				<input id="rc-user" bind:value={repoForm.username} autocomplete="off" />
			</div>
			<div class="field">
				<label for="rc-pass">Password or token</label>
				<input id="rc-pass" type="password" bind:value={repoForm.password} autocomplete="new-password" placeholder={repoForm.id ? 'unchanged' : ''} />
			</div>
		</div>
		<div class="field">
			<label for="rc-ssh">SSH private key</label>
			<textarea id="rc-ssh" bind:value={repoForm.sshPrivateKey} rows="3" placeholder={repoForm.id ? 'unchanged' : '-----BEGIN OPENSSH PRIVATE KEY-----'}></textarea>
		</div>
		<div class="row">
			<button class="primary" type="submit">{repoForm.id ? 'Save' : 'Add'}</button>
			{#if repoForm.id}<button type="button" onclick={() => (repoForm = blankRepo())}>Cancel</button>{/if}
		</div>
	</form>
</section>

<section class="card">
	<h2><span class="hicon"><Icon name="container" size={17} /></span>Registry credentials <span class="muted small">— for pulling Docker images</span></h2>
	<p class="muted small">Private image registries (e.g. <code>ghcr.io</code>, <code>registry.example.com:5000</code>) — a host, not a URL. For Git repositories use Repository credentials above.</p>
	{#if !loaded && !error}{@render loading('Registry credentials')}{:else if regs.length}
		<div class="scroll-x"><table>
			<thead><tr><th>Registry</th><th>Username</th><th>Password</th><th><span class="sr-only">Actions</span></th></tr></thead>
			<tbody>
				{#each regs as c (c.id)}
					<tr>
						<td class="mono">{c.registry}</td>
						<td>{c.username}</td>
						<td>{c.hasPassword ? 'set' : 'not set'}</td>
						<td class="right">
							<button onclick={() => (regForm = { ...blankReg(), id: c.id, registry: c.registry, username: c.username })}>Edit</button>
							<button class="danger" onclick={() => del('registry-credentials', c.id, c.registry)}>Delete</button>
						</td>
					</tr>
				{/each}
			</tbody>
		</table></div>
	{/if}
	<form onsubmit={saveReg}>
		<h3>{regForm.id ? 'Edit credential' : 'Add credential'}</h3>
		<div class="grid">
			<div class="field">
				<label for="rg-host">Registry</label>
				<input id="rg-host" bind:value={regForm.registry} required placeholder="ghcr.io" pattern="[^/:\s]+(:[0-9]+)?" title="A registry host like ghcr.io or registry.example.com:5000 — not a URL. Git repositories go under Repository credentials." autocomplete="off" />
			</div>
			<div class="field">
				<label for="rg-user">Username</label>
				<input id="rg-user" bind:value={regForm.username} required autocomplete="off" />
			</div>
			<div class="field">
				<label for="rg-pass">Password</label>
				<input id="rg-pass" type="password" bind:value={regForm.password} autocomplete="new-password" required={!regForm.id} placeholder={regForm.id ? 'unchanged' : ''} />
			</div>
		</div>
		<div class="row">
			<button class="primary" type="submit">{regForm.id ? 'Save' : 'Add'}</button>
			{#if regForm.id}<button type="button" onclick={() => (regForm = blankReg())}>Cancel</button>{/if}
		</div>
	</form>
</section>

<section class="card" id="encryption-keys">
	<h2><span class="hicon"><Icon name="lock" size={17} /></span>Encryption keys <span class="muted small">— the people who can open and edit the Hosts' secrets</span></h2>
	<p class="muted small">Public age keys only (<code>age1…</code>): make yours with <code>omegacd keygen</code> and add its public half here. Each Host's
		secrets are encrypted for its Host Key and the keys covering it, by <code>omegacd secrets init</code>, the Host card's rule and the import;
		after a change, run <code>omegacd secrets rekey</code> in each repository. Keep one key offline for recovery. This list decides who can
		<em>read</em> the secrets; who may <em>change</em> them is decided in Git (branch protection, reviews).</p>
	{#if !loaded && !error}{@render loading('Encryption keys')}{:else if keys.length}
		<div class="scroll-x"><table>
			<thead><tr><th>Name</th><th>Public key</th><th>Hosts</th><th><span class="sr-only">Actions</span></th></tr></thead>
			<tbody>
				{#each keys as k (k.name)}
					<tr>
						<td>{k.name}</td>
						<td class="mono" title={k.recipient}>{shortKey(k.recipient)}</td>
						<td>{covers(k)}</td>
						<td class="right">
							<button onclick={() => (keyForm = { editing: true, name: k.name, recipient: k.recipient, allHosts: k.allHosts, hosts: [...k.hosts] })}>Edit</button>
							<button class="danger" onclick={() => delKey(k)}>Delete</button>
						</td>
					</tr>
				{/each}
			</tbody>
		</table></div>
	{:else if loaded}
		<p class="warn small" role="note"><Icon name="alert" size={14} />No keys: only the Hosts can decrypt their secrets, so nobody can edit them and a lost Host loses them. Add yours.</p>
	{/if}
	<form onsubmit={saveKey}>
		<h3>{keyForm.editing ? `Edit ${keyForm.name}` : 'Add key'}</h3>
		<div class="grid">
			<div class="field">
				<label for="ek-name">Name</label>
				<input id="ek-name" bind:value={keyForm.name} required readonly={keyForm.editing} placeholder="Ana's laptop" autocomplete="off" />
			</div>
			<div class="field">
				<label for="ek-key">Public key</label>
				<input id="ek-key" class="mono" bind:value={keyForm.recipient} required pattern="\s*age1[0-9a-z]+\s*" title="An age public key, age1…: never the private key (AGE-SECRET-KEY-1…)" placeholder="age1…" autocomplete="off" />
			</div>
		</div>
		<fieldset class="hosts">
			<legend class="small">Hosts it covers</legend>
			<label><input type="radio" name="ek-all" checked={keyForm.allHosts} onchange={() => (keyForm.allHosts = true)} />All Hosts</label>
			<label><input type="radio" name="ek-all" checked={!keyForm.allHosts} onchange={() => (keyForm.allHosts = false)} />These Hosts:</label>
			{#each hostNames as h (h)}
				<label><input type="checkbox" value={h} bind:group={keyForm.hosts} disabled={keyForm.allHosts} />{h}</label>
			{/each}
		</fieldset>
		<div class="row">
			<button class="primary" type="submit" disabled={!keyForm.allHosts && !keyForm.hosts.length}>{keyForm.editing ? 'Save' : 'Add'}</button>
			{#if keyForm.editing}<button type="button" onclick={() => (keyForm = blankKey())}>Cancel</button>{/if}
		</div>
	</form>
</section>

<section class="card">
	<h2><span class="hicon"><Icon name="key" size={17} /></span>API tokens</h2>
	<p class="muted small">Use as <code>Authorization: Bearer &lt;token&gt;</code>.</p>
	{#if newToken}
		<div class="newtoken" role="status">
			<p class="small">Copy this token now. It will not be shown again.</p>
			<div class="row">
				<code class="tok">{newToken}</code>
				<button onclick={copy}>{copied ? 'Copied' : 'Copy'}</button>
				<button class="ghost" onclick={() => (newToken = '')}>Dismiss</button>
			</div>
		</div>
	{/if}
	{#if !loaded && !error}{@render loading('API tokens')}{:else if tokens.length}
		<div class="scroll-x"><table>
			<thead><tr><th>Name</th><th>Created</th><th>Last used</th><th><span class="sr-only">Actions</span></th></tr></thead>
			<tbody>
				{#each tokens as t (t.id)}
					<tr>
						<td>{t.name}</td>
						<td>{ago(t.createdAt)}</td>
						<td>{t.lastUsed ? ago(t.lastUsed) : 'Never'}</td>
						<td class="right"><button class="danger" onclick={() => del('tokens', t.id, `the token “${t.name}”`)}>Delete</button></td>
					</tr>
				{/each}
			</tbody>
		</table></div>
	{/if}
	<form class="row tokform" onsubmit={createToken}>
		<label class="sr-only" for="tk-name">Token name</label>
		<input id="tk-name" bind:value={tokenName} required placeholder="Token name, e.g. ci" autocomplete="off" />
		<button class="primary" type="submit">Create token</button>
	</form>
</section>

{#if asking}
	<Dialog bind:open={askOpen} title={asking.title}>
		{#if asking.body}<p>{asking.body}</p>{:else}<p>It can't be undone.</p>{/if}
		{#snippet actions()}
			<button onclick={() => (askOpen = false)}>Cancel</button>
			<button class="danger" onclick={() => ((askOpen = false), asking?.go())}><Icon name="trash" size={15} />Delete</button>
		{/snippet}
	</Dialog>
{/if}

<style>
	.sub { margin: 0.15rem 0 1.2rem; }
	section { margin-bottom: 1.2rem; }
	h2 { display: flex; align-items: center; gap: 0.6rem; margin-bottom: 0.75rem; } /* one heading-to-text spacing in every card */
	.hicon { width: 32px; height: 32px; border-radius: 9px; display: grid; place-items: center; color: var(--accent-text); background: color-mix(in srgb, var(--accent) 13%, transparent); }
	form h3 { padding-top: 1rem; border-top: 1px dashed var(--border); }
	tbody tr:hover { background: color-mix(in srgb, var(--surface0) 35%, transparent); }
	section > p { margin: 0 0 0.8rem; }
	h3 { margin: 1.2rem 0 0.6rem; }
	.grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(200px, 1fr)); gap: 0 1rem; }
	.right { text-align: right; white-space: nowrap; }
	.tokform { margin-top: 1rem; max-width: 520px; flex-wrap: nowrap; }
	.newtoken { border: 1px solid color-mix(in srgb, var(--green) 45%, transparent); background: color-mix(in srgb, var(--green) 10%, transparent); border-radius: var(--radius); padding: 0.6rem 0.8rem; margin-bottom: 1rem; }
	.newtoken p { margin: 0 0 0.4rem; }
	.tok { background: var(--crust); padding: 0.3rem 0.5rem; border-radius: 4px; word-break: break-all; flex: 1; }
	.narrow { max-width: 24rem; }
	.src { display: grid; grid-template-columns: max-content minmax(0, 1fr); gap: 0.35rem 1rem; margin: 0 0 0.8rem; font-size: 0.9rem; }
	.src dt { color: var(--subtext0); }
	.src dd { margin: 0; min-width: 0; overflow-wrap: anywhere; }
	.ok { color: var(--green-text); }
	.bad { color: var(--red-text); }
	.warn { color: var(--yellow-text); display: flex; align-items: center; gap: 0.4rem; }
	.hosts { border: 0; padding: 0; margin: 0 0 0.8rem; display: flex; flex-wrap: wrap; gap: 0.4rem 1rem; align-items: center; }
	.hosts legend { padding: 0; margin-bottom: 0.3rem; color: var(--subtext0); width: 100%; }
	.hosts label { display: inline-flex; align-items: center; gap: 0.35rem; }
</style>
