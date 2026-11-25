<script lang="ts">
	import { onDestroy, onMount } from 'svelte';
	import type { Sequencer } from '$lib/sequencer.svelte';
	import {
		clamp,
		floorTick,
		GRID_TICKS,
		isBlackKey,
		MAX_PITCH,
		MIN_PITCH,
		noteName,
		PPQ,
		BEATS_PER_BAR,
		snapTick,
		type NoteEvent
	} from '$lib/sequence';

	let { sequencer }: { sequencer: Sequencer } = $props();

	const KEYBOARD_HEIGHT = 64;
	const DEFAULT_PX_PER_TICK = 0.12;
	const DEFAULT_PX_PER_SEMITONE = 20;
	const MIN_PX_PER_TICK = 0.02;
	const MAX_PX_PER_TICK = 0.8;
	const MIN_PX_PER_SEMITONE = 9;
	const MAX_PX_PER_SEMITONE = 48;

	type Palette = {
		canvas: string;
		surface: string;
		line: string;
		fg: string;
		muted: string;
		accent: string;
		danger: string;
	};

	type PointerInfo = {
		x: number;
		y: number;
		startX: number;
		startY: number;
		region: 'grid' | 'keys';
		key?: number;
		source?: string;
	};

	type DragState =
		| {
				kind: 'pan';
				pointerId: number;
				startX: number;
				startY: number;
				startBottomTick: number;
				startScrollX: number;
				moved: boolean;
		  }
		| {
				kind: 'move';
				pointerId: number;
				noteId: string;
				startX: number;
				startY: number;
				startTick: number;
				startKey: number;
		  }
		| {
				kind: 'resize';
				pointerId: number;
				noteId: string;
				startX: number;
				startY: number;
				startTick: number;
				startLength: number;
		  };

	type PinchState = {
		ids: [number, number];
		distance: number;
		pxPerTick: number;
		pxPerSemitone: number;
		tickAtMid: number;
		pitchAtMid: number;
	};

	let canvas = $state<HTMLCanvasElement | null>(null);
	let width = $state(0);
	let height = $state(0);
	let selectedId = $state<string | null>(null);

	let pxPerTick = $state(DEFAULT_PX_PER_TICK);
	let pxPerSemitone = $state(DEFAULT_PX_PER_SEMITONE);
	let scrollX = $state(0);
	let follow = $state(true);
	let manualBottomTick = $state(0);

	let centered = false;
	let wasPlaying = false;
	let lastSeek = 0;
	let dpr = 1;
	let paletteCache: Palette | null = null;
	let drawHandle: number | null = null;
	const pointers = new Map<number, PointerInfo>();
	let drag: DragState | null = null;
	let pinch: PinchState | null = null;

	let selectedNote = $derived(
		sequencer.sequence.notes.find((note) => note.id === selectedId) ?? null
	);
	let gridHeight = $derived(Math.max(0, height - KEYBOARD_HEIGHT));
	let bottomTick = $derived(
		clamp(follow ? sequencer.playheadTick : manualBottomTick, 0, sequencer.lengthTicks)
	);
	let pitchWidth = $derived((MAX_PITCH - MIN_PITCH + 1) * pxPerSemitone);
	let maxScroll = $derived(Math.max(0, pitchWidth - width));
	let scroll = $derived(clamp(scrollX, 0, maxScroll));
	let pitchOrigin = $derived(Math.max(0, (width - pitchWidth) / 2));

	onMount(() => {
		if (window.matchMedia('(pointer: coarse)').matches) {
			pxPerTick = 0.16;
			pxPerSemitone = 22;
			centered = false;
		}
	});

	onDestroy(() => {
		if (drawHandle !== null) cancelAnimationFrame(drawHandle);
		for (const pointer of pointers.values()) {
			if (pointer.source && pointer.key !== undefined) sequencer.releaseSource(pointer.source);
		}
		pointers.clear();
		drag = null;
		pinch = null;
	});

	$effect(() => {
		if (centered || width <= 0) return;
		centered = true;
		scrollX = clamp(
			(60 - MIN_PITCH) * pxPerSemitone - width / 2,
			0,
			Math.max(0, pitchWidth - width)
		);
	});

	$effect(() => {
		const element = canvas;
		if (!element || width <= 0 || height <= 0) return;
		dpr = Math.min(window.devicePixelRatio || 1, 2);
		const pixelWidth = Math.round(width * dpr);
		const pixelHeight = Math.round(height * dpr);
		if (element.width !== pixelWidth) element.width = pixelWidth;
		if (element.height !== pixelHeight) element.height = pixelHeight;
		scheduleDraw();
	});

	$effect(() => {
		void sequencer.revision;
		void sequencer.playheadTick;
		void sequencer.soundingKeys;
		void sequencer.playing;
		void sequencer.lengthTicks;
		void selectedId;
		void bottomTick;
		void pxPerTick;
		void pxPerSemitone;
		void scroll;
		void width;
		void height;
		void gridHeight;
		scheduleDraw();
	});

	$effect(() => {
		const playing = sequencer.playing;
		if (playing && !wasPlaying) follow = true;
		wasPlaying = playing;
	});

	$effect(() => {
		const revision = sequencer.seekRevision;
		if (revision === lastSeek) return;
		lastSeek = revision;
		follow = true;
	});

	$effect(() => {
		if (selectedId && !sequencer.sequence.notes.some((note) => note.id === selectedId)) {
			selectedId = null;
		}
	});

	function tickY(tick: number): number {
		return gridHeight - (tick - bottomTick) * pxPerTick;
	}

	function pitchX(pitch: number): number {
		return pitchOrigin + (pitch - MIN_PITCH) * pxPerSemitone - scroll;
	}

	function tickAtY(y: number): number {
		return bottomTick + (gridHeight - y) / pxPerTick;
	}

	function pitchAtX(x: number): number {
		return MIN_PITCH + (x - pitchOrigin + scroll) / pxPerSemitone;
	}

	function pitchInRange(value: number): boolean {
		return value >= MIN_PITCH && value < MAX_PITCH + 1;
	}

	function visiblePitches(): { first: number; last: number } {
		return {
			first: clamp(Math.floor(pitchAtX(0)), MIN_PITCH, MAX_PITCH),
			last: clamp(Math.ceil(pitchAtX(width)), MIN_PITCH, MAX_PITCH)
		};
	}

	function noteRect(note: NoteEvent): { x: number; y: number; w: number; h: number } {
		const x = pitchX(note.key);
		const bottom = tickY(note.startTick);
		const h = Math.max(4, note.lengthTicks * pxPerTick);
		return { x, y: bottom - h, w: pxPerSemitone, h };
	}

	function hitNote(x: number, y: number): NoteEvent | null {
		const notes = sequencer.sequence.notes;
		for (let index = notes.length - 1; index >= 0; index--) {
			const rect = noteRect(notes[index]);
			if (x >= rect.x && x <= rect.x + rect.w && y >= rect.y && y <= rect.y + rect.h) {
				return notes[index];
			}
		}
		return null;
	}

	function palette(element: HTMLCanvasElement): Palette {
		if (paletteCache) return paletteCache;
		const style = getComputedStyle(element);
		const read = (name: string, fallback: string) => style.getPropertyValue(name).trim() || fallback;
		paletteCache = {
			canvas: read('--color-canvas', '#0c0d10'),
			surface: read('--color-surface', '#14161b'),
			line: read('--color-line', '#2a2f39'),
			fg: read('--color-fg', '#e6e8ee'),
			muted: read('--color-muted', '#98a0ae'),
			accent: read('--color-accent', '#6ea8fe'),
			danger: read('--color-danger', '#f07178')
		};
		return paletteCache;
	}

	function drawPitchColumns(
		context: CanvasRenderingContext2D,
		colors: Palette,
		gridH: number
	): void {
		const { first, last } = visiblePitches();

		for (let pitch = first; pitch <= last; pitch++) {
			const x = pitchX(pitch);
			if (isBlackKey(pitch)) {
				context.fillStyle = 'rgba(255, 255, 255, 0.035)';
				context.fillRect(x, 0, pxPerSemitone, gridH);
			}
			if (pitch % 12 === 0) {
				context.strokeStyle = 'rgba(255, 255, 255, 0.12)';
				context.beginPath();
				context.moveTo(Math.round(x) + 0.5, 0);
				context.lineTo(Math.round(x) + 0.5, gridH);
				context.stroke();
			}
		}

		context.strokeStyle = 'rgba(255, 255, 255, 0.045)';
		context.beginPath();
		for (let pitch = first; pitch <= last + 1; pitch++) {
			const x = Math.round(pitchX(pitch)) + 0.5;
			context.moveTo(x, 0);
			context.lineTo(x, gridH);
		}
		context.stroke();
	}

	function drawTimeGrid(
		context: CanvasRenderingContext2D,
		colors: Palette,
		gridH: number
	): void {
		const first = Math.floor(bottomTick / GRID_TICKS) * GRID_TICKS;
		const last = bottomTick + gridH / pxPerTick;

		context.save();
		context.font = '10px ui-monospace, SFMono-Regular, Menlo, monospace';
		context.textBaseline = 'bottom';

		for (let tick = first; tick <= last + GRID_TICKS; tick += GRID_TICKS) {
			if (tick < 0) continue;
			const y = Math.round(tickY(tick)) + 0.5;
			if (y < 0 || y > gridH) continue;
			const isBar = tick % (PPQ * BEATS_PER_BAR) === 0;
			const isBeat = tick % PPQ === 0;
			context.strokeStyle = isBar
				? 'rgba(230, 232, 238, 0.22)'
				: isBeat
					? 'rgba(230, 232, 238, 0.12)'
					: 'rgba(230, 232, 238, 0.05)';
			context.beginPath();
			context.moveTo(0, y);
			context.lineTo(width, y);
			context.stroke();

			if (isBar) {
				const bar = tick / (PPQ * BEATS_PER_BAR) + 1;
				context.globalAlpha = 0.7;
				context.fillStyle = colors.muted;
				context.fillText(String(bar), 4, y - 2);
				context.globalAlpha = 1;
			}
		}

		context.restore();
	}

	function drawNotes(
		context: CanvasRenderingContext2D,
		colors: Palette,
		gridH: number
	): void {
		const notes = sequencer.sequence.notes;
		if (!notes.length) {
			context.save();
			context.fillStyle = colors.muted;
			context.font = '12px ui-sans-serif, system-ui, sans-serif';
			context.textAlign = 'center';
			context.textBaseline = 'middle';
			context.globalAlpha = 0.8;
			context.fillText('Tap or click the grid to add a note', width / 2, gridH / 2);
			context.restore();
			return;
		}

		context.save();
		context.beginPath();
		context.rect(0, 0, width, gridH);
		context.clip();

		for (const note of notes) {
			const x = pitchX(note.key) + 1;
			const noteWidth = Math.max(3, pxPerSemitone - 2);
			const startY = tickY(note.startTick);
			const noteHeight = Math.max(4, note.lengthTicks * pxPerTick);
			const y = startY - noteHeight;
			if (x + noteWidth < 0 || x > width || y > gridH || startY < 0) continue;

			const selected = note.id === selectedId;
			const sounding = sequencer.soundingKeys.has(note.key);
			context.globalAlpha = 0.55 + note.velocity * 0.35;
			context.fillStyle = sounding ? colors.fg : colors.accent;
			context.fillRect(x, y, noteWidth, noteHeight);
			context.globalAlpha = 1;

			if (selected) {
				context.strokeStyle = colors.fg;
				context.lineWidth = 1;
				context.strokeRect(x + 0.5, y + 0.5, noteWidth - 1, noteHeight - 1);
				context.fillStyle = colors.danger;
				context.fillRect(x, y, noteWidth, Math.min(6, Math.max(3, noteHeight * 0.3)));
			}
		}

		context.restore();
	}

	function drawKeyboard(
		context: CanvasRenderingContext2D,
		colors: Palette,
		gridH: number
	): void {
		context.fillStyle = colors.surface;
		context.fillRect(0, gridH, width, height - gridH);

		const { first, last } = visiblePitches();

		for (let pitch = first; pitch <= last; pitch++) {
			const x = pitchX(pitch);
			const black = isBlackKey(pitch);
			const active = sequencer.soundingKeys.has(pitch);
			context.fillStyle = active ? colors.accent : black ? colors.canvas : colors.fg;
			context.fillRect(x, gridH + 1, pxPerSemitone, height - gridH - 1);

			if (!active) {
				context.strokeStyle = colors.line;
				context.lineWidth = 1;
				context.strokeRect(
					Math.round(x) + 0.5,
					gridH + 1.5,
					Math.max(0, pxPerSemitone - 1),
					Math.max(0, height - gridH - 3)
				);
			}

			if (pitch % 12 === 0 && pxPerSemitone >= 12) {
				context.fillStyle = active ? colors.canvas : black ? colors.fg : colors.canvas;
				context.font = '9px ui-sans-serif, system-ui, sans-serif';
				context.textAlign = 'center';
				context.textBaseline = 'bottom';
				context.fillText(noteName(pitch), x + pxPerSemitone / 2, height - 5);
			}
		}

		context.strokeStyle = colors.line;
		context.lineWidth = 1;
		context.beginPath();
		context.moveTo(0, gridH + 0.5);
		context.lineTo(width, gridH + 0.5);
		context.stroke();
	}

	function draw(): void {
		const element = canvas;
		if (!element) return;
		const context = element.getContext('2d');
		if (!context || width <= 0 || height <= 0) return;

		const colors = palette(element);
		const gridH = gridHeight;

		context.setTransform(dpr, 0, 0, dpr, 0, 0);
		context.clearRect(0, 0, width, height);
		context.fillStyle = colors.canvas;
		context.fillRect(0, 0, width, gridH);

		drawPitchColumns(context, colors, gridH);
		drawTimeGrid(context, colors, gridH);
		drawNotes(context, colors, gridH);

		const loopY = tickY(sequencer.lengthTicks);
		if (loopY > 0) {
			context.fillStyle = 'rgba(0, 0, 0, 0.24)';
			context.fillRect(0, 0, width, Math.min(gridH, loopY));
			if (loopY < gridH) {
				context.strokeStyle = colors.danger;
				context.globalAlpha = 0.65;
				context.setLineDash([4, 4]);
				context.beginPath();
				context.moveTo(0, Math.round(loopY) + 0.5);
				context.lineTo(width, Math.round(loopY) + 0.5);
				context.stroke();
				context.setLineDash([]);
				context.globalAlpha = 1;
			}
		}

		const playheadY = tickY(sequencer.playheadTick);
		if (playheadY >= 0 && playheadY < gridH - 1) {
			context.save();
			context.strokeStyle = colors.accent;
			context.globalAlpha = 0.6;
			context.setLineDash([2, 4]);
			context.beginPath();
			context.moveTo(0, Math.round(playheadY) + 0.5);
			context.lineTo(width, Math.round(playheadY) + 0.5);
			context.stroke();
			context.restore();
		}

		drawKeyboard(context, colors, gridH);

		context.fillStyle = colors.accent;
		context.fillRect(0, Math.max(0, gridH - 2), width, 2);
	}

	function scheduleDraw(): void {
		if (drawHandle !== null) return;
		drawHandle = requestAnimationFrame(() => {
			drawHandle = null;
			draw();
		});
	}

	function localPoint(event: PointerEvent): { x: number; y: number } {
		const rect = canvas?.getBoundingClientRect();
		if (!rect) return { x: 0, y: 0 };
		return { x: event.clientX - rect.left, y: event.clientY - rect.top };
	}

	function localClientPoint(clientX: number, clientY: number): { x: number; y: number } {
		const rect = canvas?.getBoundingClientRect();
		if (!rect) return { x: 0, y: 0 };
		return { x: clientX - rect.left, y: clientY - rect.top };
	}

	function startPinch(): void {
		const gridPointers = [...pointers.entries()].filter(
			([, pointer]) => pointer.region === 'grid'
		);
		const first = gridPointers[0];
		const second = gridPointers[1];
		if (!first || !second) return;

		const a = first[1];
		const b = second[1];
		const midX = (a.x + b.x) / 2;
		const midY = (a.y + b.y) / 2;
		pinch = {
			ids: [first[0], second[0]],
			distance: Math.max(1, Math.hypot(a.x - b.x, a.y - b.y)),
			pxPerTick,
			pxPerSemitone,
			tickAtMid: tickAtY(midY),
			pitchAtMid: pitchAtX(midX)
		};
		follow = false;
		manualBottomTick = bottomTick;
	}

	function movePinch(): void {
		if (!pinch) return;
		const a = pointers.get(pinch.ids[0]);
		const b = pointers.get(pinch.ids[1]);
		if (!a || !b) {
			pinch = null;
			return;
		}

		const midX = (a.x + b.x) / 2;
		const midY = (a.y + b.y) / 2;
		const distance = Math.max(1, Math.hypot(a.x - b.x, a.y - b.y));
		const factor = distance / pinch.distance;
		const nextTick = clamp(pinch.pxPerTick * factor, MIN_PX_PER_TICK, MAX_PX_PER_TICK);
		const nextSemitone = clamp(
			pinch.pxPerSemitone * factor,
			MIN_PX_PER_SEMITONE,
			MAX_PX_PER_SEMITONE
		);

		pxPerTick = nextTick;
		pxPerSemitone = nextSemitone;
		manualBottomTick = clamp(
			pinch.tickAtMid - (gridHeight - midY) / nextTick,
			0,
			sequencer.lengthTicks
		);
		const nextOrigin = Math.max(
			0,
			(width - (MAX_PITCH - MIN_PITCH + 1) * nextSemitone) / 2
		);
		const max = Math.max(0, (MAX_PITCH - MIN_PITCH + 1) * nextSemitone - width);
		scrollX = clamp(
			(pinch.pitchAtMid - MIN_PITCH) * nextSemitone - midX + nextOrigin,
			0,
			max
		);
	}

	function updateKeyboardPointer(pointer: PointerInfo, x: number, y: number): void {
		if (!pointer.source) return;

		if (y < gridHeight) {
			if (pointer.key !== undefined) {
				sequencer.releaseSource(pointer.source);
				pointer.key = undefined;
			}
			return;
		}

		const raw = pitchAtX(x);
		if (!pitchInRange(raw)) {
			if (pointer.key !== undefined) {
				sequencer.releaseSource(pointer.source);
				pointer.key = undefined;
			}
			return;
		}

		const key = clamp(Math.floor(raw), MIN_PITCH, MAX_PITCH);
		if (pointer.key === key) return;
		if (pointer.key !== undefined) sequencer.releaseSource(pointer.source);
		pointer.key = key;
		sequencer.pressKey(key, pointer.source);
	}

	function handlePointerDown(event: PointerEvent): void {
		if (event.pointerType === 'mouse' && event.button !== 0) return;
		event.preventDefault();
		const element = canvas;
		if (!element) return;

		element.focus({ preventScroll: true });
		element.setPointerCapture(event.pointerId);

		const { x, y } = localPoint(event);
		const region: 'grid' | 'keys' = y >= gridHeight ? 'keys' : 'grid';
		const pointer: PointerInfo = { x, y, startX: x, startY: y, region };
		pointers.set(event.pointerId, pointer);

		if (region === 'keys') {
			pointer.source = `manual:${event.pointerId}`;
			const raw = pitchAtX(x);
			if (!pitchInRange(raw)) return;
			const key = clamp(Math.floor(raw), MIN_PITCH, MAX_PITCH);
			pointer.key = key;
			sequencer.pressKey(key, pointer.source);
			return;
		}

		if (drag?.kind === 'move' || drag?.kind === 'resize') return;

		const gridPointerCount = [...pointers.values()].filter(
			(candidate) => candidate.region === 'grid'
		).length;
		if (gridPointerCount >= 2) {
			startPinch();
			drag = null;
			return;
		}

		const hit = hitNote(x, y);
		if (hit) {
			selectedId = hit.id;
			const rect = noteRect(hit);
			const handle = Math.min(8, Math.max(4, rect.h * 0.35));
			drag =
				y <= rect.y + handle
					? {
							kind: 'resize',
							pointerId: event.pointerId,
							noteId: hit.id,
							startX: x,
							startY: y,
							startTick: hit.startTick,
							startLength: hit.lengthTicks
						}
					: {
							kind: 'move',
							pointerId: event.pointerId,
							noteId: hit.id,
							startX: x,
							startY: y,
							startTick: hit.startTick,
							startKey: hit.key
						};
			return;
		}

		drag = {
			kind: 'pan',
			pointerId: event.pointerId,
			startX: x,
			startY: y,
			startBottomTick: bottomTick,
			startScrollX: scroll,
			moved: false
		};
	}

	function handlePointerMove(event: PointerEvent): void {
		const pointer = pointers.get(event.pointerId);
		if (!pointer) return;
		event.preventDefault();
		const { x, y } = localPoint(event);
		pointer.x = x;
		pointer.y = y;

		if (pointer.region === 'keys' && pointer.source) {
			updateKeyboardPointer(pointer, x, y);
			return;
		}

		if (pinch) {
			movePinch();
			return;
		}

		const active = drag;
		if (!active || active.pointerId !== event.pointerId) return;

		if (active.kind === 'pan') {
			const dx = x - active.startX;
			const dy = y - active.startY;
			if (!active.moved && Math.hypot(dx, dy) < 5) return;
			active.moved = true;
			follow = false;
			manualBottomTick = clamp(
				active.startBottomTick + dy / pxPerTick,
				0,
				sequencer.lengthTicks
			);
			scrollX = clamp(active.startScrollX - dx, 0, maxScroll);
			return;
		}

		if (!sequencer.sequence.notes.some((note) => note.id === active.noteId)) return;

		if (active.kind === 'move') {
			const deltaTick = (active.startY - y) / pxPerTick;
			const deltaPitch = Math.round((x - active.startX) / pxPerSemitone);
			sequencer.updateNote(active.noteId, {
				startTick: snapTick(active.startTick + deltaTick),
				key: active.startKey + deltaPitch
			});
			return;
		}

		if (active.kind === 'resize') {
			const endTick =
				active.startTick + active.startLength + (active.startY - y) / pxPerTick;
			sequencer.updateNote(active.noteId, {
				lengthTicks: Math.max(GRID_TICKS, snapTick(endTick) - active.startTick)
			});
		}
	}

	function handlePointerUp(event: PointerEvent): void {
		const pointer = pointers.get(event.pointerId);
		if (!pointer) return;

		if (pointer.source && pointer.key !== undefined) sequencer.releaseSource(pointer.source);

		if (drag?.pointerId === event.pointerId) {
			if (drag.kind === 'pan' && !drag.moved) {
				const raw = pitchAtX(pointer.startX);
				if (pitchInRange(raw)) {
					const tick = floorTick(tickAtY(pointer.startY));
					const key = clamp(Math.floor(raw), MIN_PITCH, MAX_PITCH);
					const note = sequencer.addNote(tick, key);
					selectedId = note.id;
				}
			}
			drag = null;
		}

		if (pinch && (pinch.ids[0] === event.pointerId || pinch.ids[1] === event.pointerId)) {
			pinch = null;
		}

		pointers.delete(event.pointerId);
		try {
			canvas?.releasePointerCapture(event.pointerId);
		} catch {}
	}

	function handlePointerCancel(event: PointerEvent): void {
		const pointer = pointers.get(event.pointerId);
		if (pointer?.source && pointer.key !== undefined) {
			sequencer.releaseSource(pointer.source);
		}
		if (drag?.pointerId === event.pointerId) drag = null;
		if (pinch && (pinch.ids[0] === event.pointerId || pinch.ids[1] === event.pointerId)) {
			pinch = null;
		}
		pointers.delete(event.pointerId);
	}

	function zoomAt(factor: number, x: number, y: number): void {
		const tick = tickAtY(y);
		const pitch = pitchAtX(x);
		const nextTick = clamp(pxPerTick * factor, MIN_PX_PER_TICK, MAX_PX_PER_TICK);
		const nextSemitone = clamp(
			pxPerSemitone * factor,
			MIN_PX_PER_SEMITONE,
			MAX_PX_PER_SEMITONE
		);

		pxPerTick = nextTick;
		pxPerSemitone = nextSemitone;
		follow = false;
		manualBottomTick = clamp(
			tick - (gridHeight - y) / nextTick,
			0,
			sequencer.lengthTicks
		);
		const nextOrigin = Math.max(
			0,
			(width - (MAX_PITCH - MIN_PITCH + 1) * nextSemitone) / 2
		);
		const max = Math.max(0, (MAX_PITCH - MIN_PITCH + 1) * nextSemitone - width);
		scrollX = clamp(
			(pitch - MIN_PITCH) * nextSemitone - x + nextOrigin,
			0,
			max
		);
	}

	function handleWheel(event: WheelEvent): void {
		event.preventDefault();
		const { x, y } = localClientPoint(event.clientX, event.clientY);

		if (event.ctrlKey || event.metaKey) {
			zoomAt(event.deltaY < 0 ? 1.12 : 1 / 1.12, x, y);
			return;
		}

		if (event.shiftKey) {
			scrollX = clamp(scrollX + event.deltaY, 0, maxScroll);
			return;
		}

		follow = false;
		manualBottomTick = clamp(
			bottomTick + event.deltaY / pxPerTick,
			0,
			sequencer.lengthTicks
		);
		if (event.deltaX !== 0) scrollX = clamp(scrollX + event.deltaX, 0, maxScroll);
	}

	function zoomTime(factor: number): void {
		pxPerTick = clamp(pxPerTick * factor, MIN_PX_PER_TICK, MAX_PX_PER_TICK);
	}

	function zoomPitch(factor: number): void {
		const anchorX = width / 2;
		const pitch = pitchAtX(anchorX);
		const next = clamp(
			pxPerSemitone * factor,
			MIN_PX_PER_SEMITONE,
			MAX_PX_PER_SEMITONE
		);
		if (next === pxPerSemitone) return;
		pxPerSemitone = next;
		const nextOrigin = Math.max(0, (width - (MAX_PITCH - MIN_PITCH + 1) * next) / 2);
		const max = Math.max(0, (MAX_PITCH - MIN_PITCH + 1) * next - width);
		scrollX = clamp((pitch - MIN_PITCH) * next - anchorX + nextOrigin, 0, max);
	}

	function fitLoop(): void {
		if (gridHeight <= 0 || sequencer.lengthTicks <= 0) return;
		follow = false;
		manualBottomTick = 0;
		pxPerTick = clamp(
			gridHeight / sequencer.lengthTicks,
			MIN_PX_PER_TICK,
			MAX_PX_PER_TICK
		);
	}

	function toggleFollow(): void {
		if (follow) {
			follow = false;
			manualBottomTick = bottomTick;
		} else {
			follow = true;
		}
	}

	function removeSelected(): void {
		if (!selectedId) return;
		sequencer.removeNote(selectedId);
		selectedId = null;
	}

	function handleKeyDown(event: KeyboardEvent): void {
		const target = event.target;
		if (
			target instanceof HTMLElement &&
			(target.tagName === 'INPUT' ||
				target.tagName === 'SELECT' ||
				target.tagName === 'TEXTAREA' ||
				target.isContentEditable)
		) {
			return;
		}

		if (event.key === 'Escape') {
			selectedId = null;
			return;
		}

		if ((event.key === 'Delete' || event.key === 'Backspace') && selectedId) {
			event.preventDefault();
			removeSelected();
		}
	}
</script>

<div class="relative h-full min-h-0 w-full overflow-hidden bg-surface">
	<canvas
		bind:this={canvas}
		bind:clientWidth={width}
		bind:clientHeight={height}
		class="block h-full w-full touch-none outline-none"
		tabindex="0"
		aria-label="Piano roll editor"
		onpointerdown={handlePointerDown}
		onpointermove={handlePointerMove}
		onpointerup={handlePointerUp}
		onpointercancel={handlePointerCancel}
		onwheel={handleWheel}
		onkeydown={handleKeyDown}
		oncontextmenu={(event) => event.preventDefault()}
	></canvas>

	<div class="pointer-events-none absolute inset-x-2 top-2 flex flex-wrap items-start justify-between gap-2">
		<div class="pointer-events-auto flex items-center gap-1">
			{#if selectedNote}
				<button
					type="button"
					class="min-h-8 rounded border border-line bg-raised px-2 py-1 text-[11px] leading-4 text-danger hover:border-danger"
					onclick={removeSelected}
				>
					Delete
				</button>
			{/if}
		</div>

		<div class="pointer-events-auto flex flex-wrap items-center justify-end gap-1">
			<button
				type="button"
				class="min-h-8 rounded border border-line bg-raised px-2 py-1 text-[11px] leading-4 hover:border-accent"
				title="Zoom time out"
				aria-label="Zoom time out"
				onclick={() => zoomTime(0.8)}
			>
				-
			</button>
			<button
				type="button"
				class="min-h-8 rounded border border-line bg-raised px-2 py-1 text-[11px] leading-4 hover:border-accent"
				title="Zoom time in"
				aria-label="Zoom time in"
				onclick={() => zoomTime(1.25)}
			>
				+
			</button>
			<button
				type="button"
				class="min-h-8 rounded border border-line bg-raised px-2 py-1 text-[11px] leading-4 hover:border-accent"
				title="Zoom pitch out"
				aria-label="Zoom pitch out"
				onclick={() => zoomPitch(0.85)}
			>
				P-
			</button>
			<button
				type="button"
				class="min-h-8 rounded border border-line bg-raised px-2 py-1 text-[11px] leading-4 hover:border-accent"
				title="Zoom pitch in"
				aria-label="Zoom pitch in"
				onclick={() => zoomPitch(1.18)}
			>
				P+
			</button>
			<button
				type="button"
				class="min-h-8 rounded border border-line bg-raised px-2 py-1 text-[11px] leading-4 hover:border-accent"
				title="Fit the loop in the roll"
				onclick={fitLoop}
			>
				Fit
			</button>
			<button
				type="button"
				class="min-h-8 rounded border bg-raised px-2 py-1 text-[11px] leading-4"
				class:border-accent={follow}
				class:text-accent={follow}
				class:border-line={!follow}
				title="Follow the playhead"
				aria-pressed={follow}
				onclick={toggleFollow}
			>
				Follow
			</button>
		</div>
	</div>
</div>
