<script lang="ts">
	import { onMount } from 'svelte';
	import type { Session } from '$lib/session.svelte';

	let { session, nodeId }: { session: Session; nodeId: string } = $props();

	let canvas = $state<HTMLCanvasElement | null>(null);
	let lastMove = 0;

	onMount(() => {
		const unregister = session.registerVideo(nodeId, (bitmap, frameWidth, frameHeight) => {
			const element = canvas;
			if (element) {
				if (element.width !== frameWidth) element.width = frameWidth;
				if (element.height !== frameHeight) element.height = frameHeight;
				element.getContext('2d')?.drawImage(bitmap, 0, 0);
			}
			bitmap.close();
		});

		const editorOpen = session.nodes.find((node) => node.id === nodeId)?.editor === true;
		if (editorOpen) {
			session.repaint(nodeId);
		} else {
			session.setEditor(nodeId, true);
		}

		return unregister;
	});

	function coordinates(event: PointerEvent | WheelEvent): { x: number; y: number } | null {
		const element = canvas;
		if (!element) return null;
		const rect = element.getBoundingClientRect();
		if (rect.width === 0 || rect.height === 0) return null;
		return {
			x: Math.round(((event.clientX - rect.left) / rect.width) * element.width),
			y: Math.round(((event.clientY - rect.top) / rect.height) * element.height)
		};
	}

	function pointer(event: PointerEvent, kind: 'down' | 'up' | 'move'): void {
		const position = coordinates(event);
		if (!position) return;
		const button = kind === 'move' ? -1 : event.button;
		session.pointer(nodeId, position.x, position.y, button, kind);
	}

	function move(event: PointerEvent): void {
		const now = performance.now();
		if (now - lastMove < 33) return;
		lastMove = now;
		pointer(event, 'move');
	}

	function wheel(event: WheelEvent): void {
		event.preventDefault();
		const position = coordinates(event);
		if (!position) return;
		session.scroll(nodeId, position.x, position.y, event.deltaY);
	}
</script>

<div class="flex h-full min-h-0 w-full items-center justify-center overflow-hidden">
	<canvas
		bind:this={canvas}
		width="913"
		height="569"
		class="max-h-full max-w-full rounded border border-line bg-canvas"
		tabindex="0"
		oncontextmenu={(event) => event.preventDefault()}
		onpointerdown={(event) => {
			canvas?.focus();
			canvas?.setPointerCapture(event.pointerId);
			pointer(event, 'down');
		}}
		onpointerup={(event) => {
			pointer(event, 'up');
			canvas?.releasePointerCapture(event.pointerId);
		}}
		onpointermove={move}
		onwheel={wheel}
	></canvas>
</div>
