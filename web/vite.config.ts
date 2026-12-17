import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';

export default defineConfig({
  base: './',
  plugins: [svelte()],
  server: {
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:8080',
        changeOrigin: true,
      },
      '/s': {
        target: 'http://127.0.0.1:8080',
        changeOrigin: true,
      },
      '/share-target': {
        target: 'http://127.0.0.1:8080',
        changeOrigin: true,
      },
    },
  },
});
