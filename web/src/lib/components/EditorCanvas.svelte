<script lang="ts">
	import { onMount } from 'svelte';
	import type { Session } from '$lib/session.svelte';

	let { session, nodeId }: { session: Session; nodeId: string } = $props();

	const nodeStatus = $derived(session.nodes.find((entry) => entry.id === nodeId)?.status);

	const MIN_ZOOM = 1;
	const MAX_ZOOM = 5;
	const MOVE_INTERVAL_MS = 33;
	const DRAG_THRESHOLD = 8;

	type Point = { x: number; y: number };

	type SingleGesture = {
		mode: 'single';
		id: number;
		button: number;
		start: Point;
		last: Point;
		downSent: boolean;
	};

	type PinchGesture = {
		mode: 'pinch';
		ids: [number, number];
		startDistance: number;
		startZoom: number;
		startPan: Point;
		startMid: Point;
		left: number;
		top: number;
		width: number;
		height: number;
		viewport: { width: number; height: number };
	};

	type Gesture = SingleGesture | PinchGesture;

	let canvas = $state<HTMLCanvasElement | null>(null);
	let container = $state<HTMLDivElement | null>(null);
	let zoom = $state(1);
	let panX = $state(0);
	let panY = $state(0);
	let lastMove = 0;
	let gesture: Gesture | null = null;
	let suppressSingle = false;
	const pointers = new Map<number, Point>();

	onMount(() => {
		const unregister = session.registerVideo(nodeId, (bitmap, frameWidth, frameHeight) => {
			const element = canvas;
			if (element) {
				if (element.width !== frameWidth || element.height !== frameHeight) {
					element.width = frameWidth;
					element.height = frameHeight;
					resetView();
				}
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

	function resetView(): void {
		zoom = 1;
		panX = 0;
		panY = 0;
	}

	function coordinates(clientX: number, clientY: number): Point | null {
		const element = canvas;
		if (!element) return null;
		const rect = element.getBoundingClientRect();
		if (rect.width === 0 || rect.height === 0) return null;
		return {
			x: Math.round(((clientX - rect.left) / rect.width) * element.width),
			y: Math.round(((clientY - rect.top) / rect.height) * element.height)
		};
	}

	function sendPointer(clientX: number, clientY: number, button: number, kind: 'down' | 'up' | 'move'): void {
		const position = coordinates(clientX, clientY);
		if (!position) return;
		session.pointer(nodeId, position.x, position.y, button, kind);
	}

	function localPoint(clientX: number, clientY: number): Point | null {
		const element = container;
		if (!element) return null;
		const rect = element.getBoundingClientRect();
		return { x: clientX - rect.left, y: clientY - rect.top };
	}

	function viewportSize(): { width: number; height: number } | null {
		const element = container;
		if (!element) return null;
		const rect = element.getBoundingClientRect();
		return { width: rect.width, height: rect.height };
	}

	// The canvas is flex-centered and transform-origin defaults to its center,
	// so the untransformed layout size can be recovered from the transformed
	// rect by dividing out the current scale.
	function layoutSize(): { width: number; height: number } | null {
		const element = canvas;
		if (!element) return null;
		const rect = element.getBoundingClientRect();
		return { width: rect.width / zoom, height: rect.height / zoom };
	}

	function clampZoom(value: number): number {
		return Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, value));
	}

	function clampPan(
		x: number,
		y: number,
		scale: number,
		size: { width: number; height: number },
		viewport: { width: number; height: number }
	): Point {
		const maxX = Math.max(0, (size.width * scale - viewport.width) / 2);
		const maxY = Math.max(0, (size.height * scale - viewport.height) / 2);
		return {
			x: Math.min(maxX, Math.max(-maxX, x)),
			y: Math.min(maxY, Math.max(-maxY, y))
		};
	}

	function zoomAt(nextZoom: number, focal: Point): void {
		const size = layoutSize();
		const viewport = viewportSize();
		if (!size || !viewport) return;
		const scale = clampZoom(nextZoom);
		const center = { x: viewport.width / 2, y: viewport.height / 2 };
		const contentX = (focal.x - center.x - panX) / zoom;
		const contentY = (focal.y - center.y - panY) / zoom;
		const nextPan = clampPan(
			focal.x - center.x - contentX * scale,
			focal.y - center.y - contentY * scale,
			scale,
			size,
			viewport
		);
		zoom = scale;
		panX = nextPan.x;
		panY = nextPan.y;
	}

	function pinchPoints(ids: [number, number]): [Point, Point] | null {
		const first = pointers.get(ids[0]);
		const second = pointers.get(ids[1]);
		if (!first || !second) return null;
		return [first, second];
	}

	function pinchMidpoint(ids: [number, number]): Point | null {
		const points = pinchPoints(ids);
		if (!points) return null;
		const [first, second] = points;
		return localPoint((first.x + second.x) / 2, (first.y + second.y) / 2);
	}

	function startPinch(ids: [number, number]): void {
		const points = pinchPoints(ids);
		const midpoint = pinchMidpoint(ids);
		const size = layoutSize();
		const viewport = viewportSize();
		if (!points || !midpoint || !size || !viewport) return;
		const [first, second] = points;
		const distance = Math.hypot(first.x - second.x, first.y - second.y);
		if (distance === 0) return;
		const rect = container?.getBoundingClientRect();
		if (!rect) return;
		gesture = {
			mode: 'pinch',
			ids,
			startDistance: distance,
			startZoom: zoom,
			startPan: { x: panX, y: panY },
			startMid: midpoint,
			left: rect.left,
			top: rect.top,
			width: size.width,
			height: size.height,
			viewport
		};
	}

	function pointerDown(event: PointerEvent): void {
		const element = canvas;
		if (!element) return;
		element.focus();
		element.setPointerCapture(event.pointerId);
		pointers.set(event.pointerId, { x: event.clientX, y: event.clientY });

		if (pointers.size === 1) {
			if (suppressSingle) return;
			gesture = {
				mode: 'single',
				id: event.pointerId,
				button: event.pointerType === 'mouse' ? event.button : 0,
				start: { x: event.clientX, y: event.clientY },
				last: { x: event.clientX, y: event.clientY },
				downSent: event.pointerType === 'mouse'
			};
			if (event.pointerType === 'mouse') {
				sendPointer(event.clientX, event.clientY, event.button, 'down');
			}
			return;
		}

		if (pointers.size === 2) {
			if (gesture?.mode === 'single' && gesture.downSent) {
				sendPointer(gesture.last.x, gesture.last.y, gesture.button, 'up');
			}
			gesture = null;
			const ids = [...pointers.keys()].slice(0, 2) as [number, number];
			startPinch(ids);
		}
	}

	function pointerMove(event: PointerEvent): void {
		if (!pointers.has(event.pointerId)) return;
		pointers.set(event.pointerId, { x: event.clientX, y: event.clientY });

		if (gesture?.mode === 'pinch') {
			const points = pinchPoints(gesture.ids);
			if (!points) return;
			const [first, second] = points;
			const midpoint = {
				x: (first.x + second.x) / 2 - gesture.left,
				y: (first.y + second.y) / 2 - gesture.top
			};
			const distance = Math.hypot(first.x - second.x, first.y - second.y);
			const zoomNext = clampZoom(gesture.startZoom * (distance / gesture.startDistance));
			const center = { x: gesture.viewport.width / 2, y: gesture.viewport.height / 2 };
			const ratio = zoomNext / gesture.startZoom;
			const nextPan = clampPan(
				midpoint.x - center.x - ratio * (gesture.startMid.x - center.x - gesture.startPan.x),
				midpoint.y - center.y - ratio * (gesture.startMid.y - center.y - gesture.startPan.y),
				zoomNext,
				{ width: gesture.width, height: gesture.height },
				gesture.viewport
			);
			zoom = zoomNext;
			panX = nextPan.x;
			panY = nextPan.y;
			return;
		}

		if (gesture?.mode !== 'single' || gesture.id !== event.pointerId) return;
		gesture.last = { x: event.clientX, y: event.clientY };

		if (!gesture.downSent) {
			const dx = event.clientX - gesture.start.x;
			const dy = event.clientY - gesture.start.y;
			if (Math.hypot(dx, dy) < DRAG_THRESHOLD) return;
			gesture.downSent = true;
			sendPointer(gesture.start.x, gesture.start.y, 0, 'down');
		}

		const now = performance.now();
		if (now - lastMove < MOVE_INTERVAL_MS) return;
		lastMove = now;
		sendPointer(event.clientX, event.clientY, -1, 'move');
	}

	function finishSingle(event: PointerEvent): void {
		if (gesture?.mode !== 'single' || gesture.id !== event.pointerId) return;
		if (gesture.downSent) {
			sendPointer(event.clientX, event.clientY, gesture.button, 'up');
		} else {
			// A tap: deliver the down and up together at the touch point.
			sendPointer(gesture.start.x, gesture.start.y, gesture.button, 'down');
			sendPointer(gesture.start.x, gesture.start.y, gesture.button, 'up');
		}
		gesture = null;
	}

	function pointerUp(event: PointerEvent): void {
		pointers.delete(event.pointerId);
		canvas?.releasePointerCapture(event.pointerId);
		if (gesture?.mode === 'pinch') {
			if (gesture.ids.includes(event.pointerId)) {
				gesture = null;
				suppressSingle = true;
			}
		} else {
			finishSingle(event);
		}
		if (pointers.size === 0) suppressSingle = false;
	}

	function pointerCancel(event: PointerEvent): void {
		pointers.delete(event.pointerId);
		canvas?.releasePointerCapture(event.pointerId);
		if (gesture?.mode === 'single' && gesture.id === event.pointerId && gesture.downSent) {
			sendPointer(gesture.last.x, gesture.last.y, gesture.button, 'up');
		}
		gesture = null;
		if (pointers.size === 0) suppressSingle = false;
	}

	function wheel(event: WheelEvent): void {
		event.preventDefault();
		// Trackpad pinch arrives as ctrl+wheel; zoom locally around the cursor.
		if (event.ctrlKey) {
			const focal = localPoint(event.clientX, event.clientY);
			if (focal) zoomAt(zoom * Math.exp(-event.deltaY * 0.002), focal);
			return;
		}
		const position = coordinates(event.clientX, event.clientY);
		if (!position) return;
		session.scroll(nodeId, position.x, position.y, event.deltaY);
	}
</script>

<div bind:this={container} class="relative flex h-full min-h-0 w-full items-center justify-center overflow-hidden bg-canvas">
	{#if nodeStatus === 'ready'}
		<div class="pointer-events-none absolute inset-0 z-0 flex items-center justify-center" aria-hidden="true">
			<span class="text-2xl text-muted">Painting...</span>
		</div>
	{/if}
	<canvas
		bind:this={canvas}
		width="913"
		height="569"
		class="relative z-10 max-h-full max-w-full touch-none rounded border border-line"
		style:transform={`translate(${panX}px, ${panY}px) scale(${zoom})`}
		tabindex="0"
		oncontextmenu={(event) => event.preventDefault()}
		onpointerdown={pointerDown}
		onpointerup={pointerUp}
		onpointercancel={pointerCancel}
		onpointermove={pointerMove}
		onwheel={wheel}
	></canvas>
</div>
