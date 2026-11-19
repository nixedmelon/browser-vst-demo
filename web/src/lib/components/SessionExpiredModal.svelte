<script lang="ts">
	let { message, onReconnect }: { message: string; onReconnect: () => void } = $props();
</script>

<p class="whitespace-pre-line text-sm text-muted">{message}</p>

<div class="mt-3 flex justify-end">
	<button
		class="rounded border border-accent px-3 py-1 text-xs text-accent hover:bg-accent/10"
		onclick={() => onReconnect()}
	>
		Reconnect
	</button>
</div>
