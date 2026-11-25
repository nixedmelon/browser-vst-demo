<script lang="ts">
	import { onDestroy, onMount } from 'svelte';
	import type { Session } from '$lib/session.svelte';

	let { session, target = '' }: { session: Session; target?: string } = $props();

	const whiteKeys = [
		{ key: 60, code: 'KeyA', label: 'A', note: 'C4' },
		{ key: 62, code: 'KeyS', label: 'S', note: 'D4' },
		{ key: 64, code: 'KeyD', label: 'D', note: 'E4' },
		{ key: 65, code: 'KeyF', label: 'F', note: 'F4' },
		{ key: 67, code: 'KeyG', label: 'G', note: 'G4' },
		{ key: 69, code: 'KeyH', label: 'H', note: 'A4' },
		{ key: 71, code: 'KeyJ', label: 'J', note: 'B4' },
		{ key: 72, code: 'KeyK', label: 'K', note: 'C5' }
	];

	const blackKeys = [
		{ key: 61, code: 'KeyW', label: 'W', note: 'C#4', position: 12.5 },
		{ key: 63, code: 'KeyE', label: 'E', note: 'D#4', position: 25 },
		{ key: 66, code: 'KeyT', label: 'T', note: 'F#4', position: 50 },
		{ key: 68, code: 'KeyY', label: 'Y', note: 'G#4', position: 62.5 },
		{ key: 70, code: 'KeyU', label: 'U', note: 'A#4', position: 75 }
	];

	const keyboardMap = new Map(
		[...whiteKeys, ...blackKeys].map((entry) => [entry.code, entry.key])
	);

	let active = $state<number[]>([]);
	let disposed = false;
	const held = new Set<number>();
	const activeNodes = new Map<number, string>();

	onDestroy(() => {
		disposed = true;
		releaseAll();
	});

	onMount(() => {
		window.addEventListener('keydown', handleKeyDown);
		window.addEventListener('keyup', handleKeyUp);
		window.addEventListener('blur', releaseAll);
		document.addEventListener('visibilitychange', handleVisibility);

		return () => {
			window.removeEventListener('keydown', handleKeyDown);
			window.removeEventListener('keyup', handleKeyUp);
			window.removeEventListener('blur', releaseAll);
			document.removeEventListener('visibilitychange', handleVisibility);
			releaseAll();
		};
	});

	function isTypingTarget(node: EventTarget | null): boolean {
		return (
			node instanceof HTMLElement &&
			(node.tagName === 'INPUT' ||
				node.tagName === 'TEXTAREA' ||
				node.tagName === 'SELECT' ||
				node.isContentEditable)
		);
	}

	function handleKeyDown(event: KeyboardEvent): void {
		if (event.repeat || event.ctrlKey || event.metaKey || event.altKey) return;
		if (isTypingTarget(event.target)) return;
		const key = keyboardMap.get(event.code);
		if (key === undefined) return;
		if (document.querySelector('[role="dialog"][aria-modal="true"]')) return;
		event.preventDefault();
		void press(key);
	}

	function handleKeyUp(event: KeyboardEvent): void {
		const key = keyboardMap.get(event.code);
		if (key === undefined) return;
		release(key);
	}

	function handleVisibility(): void {
		if (document.hidden) releaseAll();
	}

	async function press(key: number): Promise<void> {
		if (!target || held.has(key)) return;
		held.add(key);
		active = [...active, key];
		activeNodes.set(key, target);

		if (!session.audioStarted) {
			try {
				await session.startAudio();
			} catch {
				release(key);
				return;
			}
		}

		if (disposed || !held.has(key) || !active.includes(key)) return;
		const node = activeNodes.get(key);
		if (node) session.noteOn(node, key);
	}

	function release(key: number): void {
		held.delete(key);
		if (!active.includes(key)) return;
		const node = activeNodes.get(key) ?? target;
		activeNodes.delete(key);
		active = active.filter((candidate) => candidate !== key);
		if (node) session.noteOff(node, key);
	}

	function releaseAll(): void {
		for (const key of [...active]) release(key);
	}
</script>

<footer
	class="border-t border-line bg-surface px-2 pt-2 pb-[calc(0.5rem+env(safe-area-inset-bottom))] sm:px-4"
>
	<div class="relative mx-auto flex h-24 w-full max-w-2xl touch-none select-none sm:h-20">
		{#each whiteKeys as white}
			<button
				type="button"
				class="relative flex flex-1 items-end justify-center border border-line pb-1 text-[10px] text-canvas sm:text-xs"
				class:bg-accent={active.includes(white.key)}
				class:bg-fg={!active.includes(white.key)}
				aria-label={`Note ${white.note}, keyboard key ${white.label}`}
				onpointerdown={(event) => {
					event.preventDefault();
					void press(white.key);
				}}
				onpointerup={() => release(white.key)}
				onpointercancel={() => release(white.key)}
				onpointerleave={() => release(white.key)}
			>
				<span class="hidden sm:inline" aria-hidden="true">{white.label}</span>
				<span class="sm:hidden" aria-hidden="true">{white.note}</span>
			</button>
		{/each}

		{#each blackKeys as black}
			<button
				type="button"
				class="absolute top-0 z-10 flex h-14 w-8 -translate-x-1/2 items-end justify-center rounded-b border border-line pb-1 text-[9px] sm:h-12 sm:text-[10px]"
				class:bg-accent={active.includes(black.key)}
				class:bg-canvas={!active.includes(black.key)}
				class:text-canvas={active.includes(black.key)}
				class:text-muted={!active.includes(black.key)}
				style:left={`${black.position}%`}
				aria-label={`Note ${black.note}, keyboard key ${black.label}`}
				onpointerdown={(event) => {
					event.preventDefault();
					void press(black.key);
				}}
				onpointerup={() => release(black.key)}
				onpointercancel={() => release(black.key)}
				onpointerleave={() => release(black.key)}
			>
				<span class="hidden sm:inline" aria-hidden="true">{black.label}</span>
				<span class="sm:hidden" aria-hidden="true">{black.note}</span>
			</button>
		{/each}
	</div>
</footer>
