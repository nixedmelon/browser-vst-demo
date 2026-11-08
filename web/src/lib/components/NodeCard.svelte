<script lang="ts">
	import type { Session, NodeView } from '$lib/session.svelte';
	import EditorCanvas from './EditorCanvas.svelte';

	let {
		session,
		node,
		pending,
		onDragStart,
		onOutput,
		onInput
	}: {
		session: Session;
		node: NodeView;
		pending: boolean;
		onDragStart: (event: PointerEvent) => void;
		onOutput: () => void;
		onInput: () => void;
	} = $props();

	const level = $derived(session.levels[node.id] ?? 0);
	const width = $derived(node.editor ? 680 : 320);
</script>

<div
	class="absolute rounded-lg border bg-surface shadow-xl"
	class:border-accent={pending || session.selected === node.id}
	class:border-line={!pending && session.selected !== node.id}
	style:left={`${node.x}px`}
	style:top={`${node.y}px`}
	style:width={`${width}px`}
>
	<div
		class="flex cursor-grab items-center gap-2 border-b border-line px-3 py-2 select-none"
		role="button"
		tabindex="-1"
		aria-label={`Drag ${node.name}`}
		onpointerdown={onDragStart}
	>
		<span
			class="h-2 w-2 shrink-0 rounded-full"
			class:bg-accent={node.status === 'ready'}
			class:bg-danger={node.status === 'error' || node.status === 'offline'}
			class:bg-muted={node.status === 'starting'}
		></span>
		<span class="truncate text-sm font-medium">{node.name}</span>
		<span class="text-xs text-muted">{node.status}</span>
		<span class="ml-auto text-xs text-muted">{(level * 100).toFixed(0)}%</span>
		<button
			class="rounded border border-line px-2 py-0.5 text-xs hover:border-accent"
			onpointerdown={(event) => event.stopPropagation()}
			onclick={() => session.setEditor(node.id, !node.editor)}
		>
			{node.editor ? 'Hide' : 'Editor'}
		</button>
		<button
			class="rounded border border-line px-2 py-0.5 text-xs hover:border-danger"
			onpointerdown={(event) => event.stopPropagation()}
			onclick={() => session.removeNode(node.id)}
		>
			Remove
		</button>
	</div>

	{#if node.editor}
		<div class="p-2">
			<EditorCanvas {session} nodeId={node.id} />
		</div>
	{/if}

	{#if node.error}
		<div class="border-t border-line px-3 py-1 text-xs text-danger">{node.error}</div>
	{/if}

	{#if node.kind !== 'instrument'}
		<button
			class="absolute top-5 -left-2 h-4 w-4 rounded-full border border-line bg-raised hover:bg-accent"
			title="input"
			onpointerdown={(event) => event.stopPropagation()}
			onclick={onInput}
		></button>
	{/if}
	<button
		class="absolute top-5 -right-2 h-4 w-4 rounded-full border border-line bg-raised hover:bg-accent"
		class:bg-accent={pending}
		title="output"
		onpointerdown={(event) => event.stopPropagation()}
		onclick={onOutput}
	></button>
</div>
