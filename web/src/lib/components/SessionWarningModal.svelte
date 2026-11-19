<script lang="ts">
	let { expiresAt }: { expiresAt: number } = $props();

	let now = $state(Date.now());
	let remaining = $derived(Math.max(0, Math.ceil((expiresAt - now) / 1000)));

	$effect(() => {
		const timer = setInterval(() => {
			now = Date.now();
		}, 1000);
		return () => clearInterval(timer);
	});
</script>

<p class="text-sm text-muted">
	Session ends in <span class="font-mono text-fg">{remaining}s</span>
</p>
