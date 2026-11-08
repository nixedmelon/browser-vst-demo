<script lang="ts">
	import { onDestroy } from 'svelte';
	import type { Session, NodeView } from '$lib/session.svelte';
	import NodeCard from './NodeCard.svelte';

	let { session }: { session: Session } = $props();

	let pendingFrom = $state('');
	let graph = $state<HTMLDivElement | null>(null);
	let dragging = $state<{ id: string; offsetX: number; offsetY: number } | null>(null);

	const graphContainerBoundingRect = $derived.by(() => {
		if(!graph) return null;
		return graph.getBoundingClientRect();
	});

	const WIDTH = 4000;
	const HEIGHT = 3000;

	function cardWidth(node: NodeView): number {
		return node.editor ? 680 : 320;
	}

	function startDrag(node: NodeView, event: PointerEvent): void {
		event.preventDefault();
		if (!graph) return;
		const rect = graph.getBoundingClientRect();
		const x = event.clientX - rect.left + graph.scrollLeft;
		const y = event.clientY - rect.top + graph.scrollTop;
		dragging = { id: node.id, offsetX: x - node.x, offsetY: y - node.y };
		session.selected = node.id;
		window.addEventListener('pointermove', moveDrag);
		window.addEventListener('pointerup', endDrag);
	}

	function moveDrag(event: PointerEvent): void {
		if (!dragging || !graph) return;
		const rect = graph.getBoundingClientRect();
		const node = session.nodes.find((candidate) => candidate.id === dragging?.id);
		if (!node) return;
		node.x = Math.max(0, event.clientX - rect.left + graph.scrollLeft - dragging.offsetX);
		node.y = Math.max(0, event.clientY - rect.top + graph.scrollTop - dragging.offsetY);
	}

	function endDrag(): void {
		dragging = null;
		window.removeEventListener('pointermove', moveDrag);
		window.removeEventListener('pointerup', endDrag);
	}

	onDestroy(endDrag);

	function selectOutput(node: NodeView): void {
		pendingFrom = pendingFrom === node.id ? '' : node.id;
	}

	function selectInput(node: NodeView): void {
		if (!pendingFrom || pendingFrom === node.id) return;
		session.connectNodes(pendingFrom, node.id);
		pendingFrom = '';
	}

	function edgePath(from: NodeView, to: NodeView): string {
		const x1 = from.x + cardWidth(from);
		const y1 = from.y + 28;
		const x2 = to.x;
		const y2 = to.y + 28;
		const offset = Math.max(60, Math.abs(x2 - x1) / 2);
		return `M ${x1} ${y1} C ${x1 + offset} ${y1}, ${x2 - offset} ${y2}, ${x2} ${y2}`;
	}
</script>

<div bind:this={graph} class="h-full w-full overflow-auto">
	{#if graphContainerBoundingRect}
		<div class="relative h-full">
			<svg class="pointer-events-none absolute left-0 top-0" width={graphContainerBoundingRect.width} height={graphContainerBoundingRect.height}>
				{#each session.edges as edge (edge.from + edge.to)}
					{@const from = session.nodes.find((node) => node.id === edge.from)}
					{@const to = session.nodes.find((node) => node.id === edge.to)}
					{#if from && to}
						<path d={edgePath(from, to)} fill="none" stroke="var(--color-line)" stroke-width="2" />
					{/if}
				{/each}
			</svg>

			{#each session.nodes as node (node.id)}
				<NodeCard
						{session}
						{node}
						pending={pendingFrom === node.id}
						onDragStart={(event) => startDrag(node, event)}
						onOutput={() => selectOutput(node)}
						onInput={() => selectInput(node)}
				/>
			{/each}

			{#if session.nodes.length === 0}
				<div class="absolute inset-0 flex items-center justify-center text-sm text-muted">
					Add a plugin from the toolbar to create a container.
				</div>
			{/if}
		</div>
	{/if}
</div>
