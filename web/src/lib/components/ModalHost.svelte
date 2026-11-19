<script lang="ts">
	import type { ModalController } from '$lib/modal.svelte';

	let { modal }: { modal: ModalController } = $props();
</script>

<svelte:window
	onkeydown={(event) => {
		if (event.key !== 'Escape') return;
		const entry = modal.current;
		if (!entry || entry.dismissible === false) return;
		event.preventDefault();
		modal.dismiss(entry.id);
	}}
/>

{#if modal.current}
	{@const entry = modal.current}
	<div class="fixed inset-0 z-50 flex items-center justify-center p-4">
		{#if entry.dismissible !== false}
			<button
				type="button"
				class="absolute inset-0 bg-black/60"
				aria-label="Dismiss dialog"
				onclick={() => modal.dismiss(entry.id)}
			></button>
		{:else}
			<div class="absolute inset-0 bg-black/60"></div>
		{/if}

		<div
			class="relative z-10 max-h-[85vh] w-full max-w-lg overflow-y-auto rounded-lg border border-line bg-surface p-4 shadow-xl"
			role="dialog"
			aria-modal="true"
			aria-label={entry.title ?? 'Message'}
		>
			{#if entry.title}
				<h2 class="mb-2 text-base font-semibold">{entry.title}</h2>
			{/if}

			{#if entry.message}
				<p class="whitespace-pre-line text-sm text-muted">{entry.message}</p>
			{/if}

			{#if entry.content}
				{@render entry.content()}
			{/if}

			{#if entry?.component}
				{@const Body = entry?.component}
				{@const props = entry?.props ?? {}}
				{#if Body}
					<div class="text-sm">
						<Body {...props} />
					</div>
				{/if}
			{/if}

			{#if entry.dismissible !== false}
				<div class="mt-4 flex justify-end">
					<button
						class="rounded border border-line px-3 py-1 text-xs hover:border-accent"
						onclick={() => modal.dismiss(entry.id)}
					>
						{entry.dismissLabel ?? 'Dismiss'}
					</button>
				</div>
			{/if}
		</div>
	</div>
{/if}
e