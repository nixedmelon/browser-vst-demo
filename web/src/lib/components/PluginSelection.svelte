<script lang="ts">
    import type {Plugin} from "$lib/protocol";
    import {tv} from "tailwind-variants";

    type PluginFilter = 'all' | 'instrument' | 'effect';

    let {
        plugins,
        onSelect,
        showCancel = false,
        onCancel = () => {}
    }: {
        plugins: Plugin[],
        onSelect: (key: string) => void,
        showCancel?: boolean,
        onCancel?: () => void
    } = $props();

    let kind = $state<PluginFilter>('all');
    let visiblePlugins = $derived(kind === 'all' ? plugins : plugins.filter((plugin) => plugin.kind === kind));

    const filterVariant = tv({
        base: "text-sm cursor-pointer",
        variants: {
            variant: {
                true: "text-orange-500",
                false: "text-gray-200"
            }
        }
    });

    const onFilterButtonClick = (e: Event) => {
        const { value } = (e.currentTarget as HTMLButtonElement);
        kind = value as PluginFilter;
    }

    const onPluginSelect = (e: Event) => {
        const value = (e.currentTarget as HTMLButtonElement).value
        onSelect(value);
    }
</script>
<div class="mb-3 flex items-center gap-3">
    {#if showCancel}
        <button onclick={onCancel} class="rounded border font-mono border-orange-500 px-2 py-1 text-xs hover:border-accent">
            Cancel
        </button>
    {/if}
    <div class="flex items-center gap-2">
        <span class="text-sm text-gray-400">Filter by</span>
        <button class={filterVariant({ variant: kind === "all" })} onclick={onFilterButtonClick} value="all">All</button>
        <button class={filterVariant({ variant: kind === "instrument" })} onclick={onFilterButtonClick} value="instrument">Instruments</button>
        <button class={filterVariant({ variant: kind === "effect" })} onclick={onFilterButtonClick} value="effect">Effects</button>
    </div>
</div>
{#if visiblePlugins.length}
    <div class="grid gap-3 grid-cols-1 sm:grid-cols-2 md:grid-cols-3 pb-3">
        {#each visiblePlugins as plugin (plugin.key)}
            <div class="h-30 !bg-center !bg-cover flex items-center justify-center" style="background: url('/image/plugin/{plugin.key}.jpg')">
                <div class="flex flex-col gap-2 bg-black/80 border border-zinc-800 w-3/4 p-2 rounded">
                    <button value={plugin.key} onclick={onPluginSelect} class="block w-full cursor-pointer hover:text-blue-400">
                        {plugin.name}
                    </button>
                    <div class="flex justify-center items-center text-xs gap-2">
                        {#if plugin.demo}
                            <span class="text-orange-400 text-xs p-0.5 border border-b-orange-400">Demo</span>
                        {/if}
                        <a class="underline hover:text-blue-400" target="_blank" href={plugin.url}>{plugin.developer}</a>
                    </div>
                </div>
            </div>
        {/each}
    </div>
{/if}
