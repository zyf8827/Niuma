import { defineConfig, type ProxyOptions } from 'vite';
import react from '@vitejs/plugin-react';

// The backend rejects cross-origin writes with CrossOriginProtection, so the
// proxy must rewrite Origin to match the rewritten Host (changeOrigin only
// rewrites Host). Otherwise requests from LAN access fail its Origin check.
function backendProxy(): ProxyOptions {
  const target = 'http://127.0.0.1:18487';
  return {
    target,
    changeOrigin: true,
    configure: (proxy) => {
      proxy.on('proxyReq', (proxyReq) => {
        proxyReq.setHeader('Origin', target);
      });
    },
  };
}

export default defineConfig({
  plugins: [react()],
  server: {
    host: true,
    port: 18488,
    strictPort: true,
    proxy: {
      '/api': backendProxy(),
      '/healthz': backendProxy(),
    },
  },
});
