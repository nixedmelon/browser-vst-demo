<script lang="ts">
	import type { Session } from '$lib/session.svelte';

	let { session }: { session: Session } = $props();
</script>

<header class="flex items-center gap-3 border-b border-line bg-surface px-4 py-2">
	<div class="text-sm font-semibold">VST Browser Demo</div>
	<div class="text-xs text-muted">session {session.status}</div>
	{#if session.error}
		<div class="text-xs text-danger">{session.error}</div>
	{/if}

	<div class="ml-auto flex items-center gap-2">
		<div class="ml-3 flex items-center gap-2">
			<span class="text-xs text-muted">master</span>
			<div class="h-1.5 w-24 overflow-hidden rounded-full bg-raised">
				<div
					class="h-full bg-accent transition-[width] duration-75"
					style:width={`${Math.min(session.master * 200, 100)}%`}
				></div>
			</div>
		</div>
	</div>
</header>
