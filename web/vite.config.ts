import adapter from '@sveltejs/adapter-static';
import { sveltekit } from '@sveltejs/kit/vite';
import { vitePreprocess } from '@sveltejs/vite-plugin-svelte';
import { defineConfig } from 'vitest/config';

export default defineConfig({
  plugins: [
    sveltekit({
      preprocess: vitePreprocess(),
      // Build a single-page app and emit it where the Go binary embeds it
      // (internal/ui/dist via //go:embed all:dist).
      adapter: adapter({
        pages: '../internal/ui/dist',
        assets: '../internal/ui/dist',
        fallback: 'index.html',
        precompress: false,
        strict: true
      }),
      // Relative asset paths so the embedded app works when served at the root.
      paths: { relative: true },
      alias: { $lib: 'src/lib' }
    })
  ],
  server: {
    // During `npm run dev`, proxy backend routes to the Go API on :8080 so the
    // SvelteKit dev server gives hot reload for the frontend only.
    proxy: {
      '/api': 'http://localhost:8080',
      '/auth': 'http://localhost:8080',
      '/ics': 'http://localhost:8080',
      '/health': 'http://localhost:8080'
    }
  },
  test: {
    include: ['src/**/*.{test,spec}.{js,ts}'],
    environment: 'node'
  }
});
