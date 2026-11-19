import { sveltekit } from '@sveltejs/kit/vite';
import tailwindcss from '@tailwindcss/vite';
import { defineConfig } from 'vite';

const gatewayTarget = process.env.VST_GATEWAY_URL ?? 'http://localhost:8080';

export default defineConfig({
	plugins: [sveltekit(), tailwindcss()],
	server: {
		port: 5175,
		strictPort: true,
		proxy: {
			'/api': {
				target: gatewayTarget,
				ws: true
			}
		}
	},
	preview: {
		port: 4175,
		strictPort: true
	}
});
