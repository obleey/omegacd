<script lang="ts">
	// What failed to load, and a way to try again (M8-01: no dead ends).
	import Icon from './Icon.svelte';

	let { message, retry }: { message: string; retry: () => void } = $props();
</script>

<div class="error load-error" role="alert">
	<Icon name="alert" size={16} /><span>{message}</span>
	<button class="sm" onclick={retry}><Icon name="refresh" size={14} />Try again</button>
</div>

<style>
	.load-error { display: flex; align-items: center; gap: 0.5rem; flex-wrap: wrap; }
	.load-error span { flex: 1; min-width: 12rem; }
</style>
