<script lang="ts">
	import { onMount } from 'svelte';
	import { Session } from '$lib/session.svelte';
	import Canvas from '$lib/components/Canvas.svelte';
	import Piano from '$lib/components/Piano.svelte';
	import Toolbar from '$lib/components/Toolbar.svelte';

	const session = new Session();
	let started = $state(false);

	onMount(() => {
		session.connect().catch((error: unknown) => {
			session.error = error instanceof Error ? error.message : String(error);
		});
		return () => session.dispose();
	});
</script>

<div class="relative flex h-dvh flex-col bg-canvas text-fg">
	<div class="flex min-h-0 flex-1 flex-col">
		<Toolbar {session} />
		<div class="grid min-h-0 flex-1 grid-cols-[auto_1fr] py-2">
			<ul class="min-h-0 w-72 border-r-zinc-800 border-r px-2 flex flex-col gap-5 even:bg-white overflow-auto">
				{#each session.plugins as plugin (plugin.key)}
					<li class="text-center">
						<div class="h-24 !bg-cover !bg-center flex items-center justify-center" style="background: url('/image/plugin/{plugin.key}.png'), url('/image/plugin/{plugin.key}.jpg')">
							<button
									class="rounded border font-mono border-zinc-700 bg-raised px-3 py-1 text-sm hover:border-accent"
									onclick={() => session.addNode(plugin.key)}
							>
								Add {plugin.name}
							</button>
						</div>
					</li>
				{/each}
			</ul>
			<main class="min-h-0">
				<Canvas {session} />
			</main>
		</div>
		<div class="shrink-0">
			<Piano {session} />
		</div>
	</div>
</div>
