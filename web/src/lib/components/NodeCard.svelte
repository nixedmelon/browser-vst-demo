<script lang="ts">
	import type { Session, NodeView } from '$lib/session.svelte';
	import EditorCanvas from './EditorCanvas.svelte';

	let {
		session,
		node,
		onRemove
	}: {
		session: Session;
		node: NodeView;
		onRemove?: (id: string) => void;
	} = $props();

	const level = $derived(session.levels[node.id] ?? 0);

	const formattedNodeStatus = $derived.by(() => {
		switch (node.status) {
			case "offline":
				return "Node offline"
			case "error":
				return "An error has occurred"
			case "starting":
				return "Preparing... this may take a few seconds"
		}
	})
</script>

<div class="flex w-fit min-h-0 flex-col overflow-hidden rounded bg-surface p-2">
	<div class="flex shrink-0 items-center gap-2 select-none mb-2">
		<span class="truncate text-sm font-medium">{node.name}</span>
		<span class="ml-auto text-xs text-muted">{(level * 100).toFixed(0)}%</span>
		<button
			class="rounded border border-line px-2 py-0.5 text-xs hover:border-danger"
			onclick={() => (onRemove ? onRemove(node.id) : session.removeNode(node.id))}
		>
			Remove
		</button>
	</div>

	<div class="min-h-0 flex-1 relative">
		{#if node.status !== "ready"}
			<div class="absolute left-0 top-0 z-20 w-full h-full flex items-center justify-center flex-col gap-2">
				<span class="text-2xl text-muted">{formattedNodeStatus}</span>
				{#if node.error}
					<div class="text-sm text-danger">{node.error}</div>
				{/if}
			</div>
		{/if}
		<EditorCanvas {session} nodeId={node.id} />
	</div>
</div>
