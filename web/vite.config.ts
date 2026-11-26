import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

export default defineConfig({
  plugins: [react()],
  server: {
    port: 18488,
    strictPort: true,
    proxy: {
      '/api': {
        target: 'http://127.0.0.1:18487',
        changeOrigin: true,
      },
      '/healthz': {
        target: 'http://127.0.0.1:18487',
        changeOrigin: true,
      },
    },
  },
});
