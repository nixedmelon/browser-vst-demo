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
</script>

<div class="flex w-fit min-h-0 flex-col overflow-hidden rounded bg-surface p-2">
	<div class="flex shrink-0 items-center gap-2 select-none mb-2">
		<span class="truncate text-sm font-medium">{node.name}</span>
		<span class="text-xs text-muted">{node.status}</span>
		{#if node.error}
			<div class="shrink-0 border-t border-line px-3 py-1 text-xs text-danger">{node.error}</div>
		{/if}
		<span class="ml-auto text-xs text-muted">{(level * 100).toFixed(0)}%</span>
		<button
			class="rounded border border-line px-2 py-0.5 text-xs hover:border-danger"
			onclick={() => (onRemove ? onRemove(node.id) : session.removeNode(node.id))}
		>
			Remove
		</button>
	</div>

	<div class="min-h-0 flex-1">
		<EditorCanvas {session} nodeId={node.id} />
	</div>
</div>
