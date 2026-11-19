<script lang="ts">

    import type {Plugin} from "$lib/protocol";

    let {plugins, onSelect}: {plugins: Plugin[], onSelect: (key: string) => void} = $props();

    const onClick = (e: Event) => {
        const value = (e.currentTarget as HTMLButtonElement).value
        onSelect(value);
    }
</script>
<div class="grid gap-3 grid-cols-5">
    {#each plugins as plugin (plugin.key)}
        <div class="h-30 !bg-center !bg-cover flex items-center justify-center" style="background: url('/image/plugin/{plugin.key}.jpg')">
            <div class="flex flex-col gap-2 bg-black/80 border border-zinc-800 w-3/4 p-2 rounded">
                <button value={plugin.key} onclick={onClick} class="block w-full">
                    {plugin.name}
                </button>
                <div class="flex justify-center items-center text-xs gap-2">
                    {#if plugin.demo}
                        <span class="text-orange-400 text-xs p-0.5 border border-b-orange-400">Demo</span>
                    {/if}
                    <a class="underline" target="_blank" href={plugin.url}>{plugin.developer}</a>
                </div>
            </div>
        </div>
    {/each}
</div>