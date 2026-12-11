import { defineConfig, type ProxyOptions } from 'vite';
import react from '@vitejs/plugin-react';

// The backend rejects cross-origin writes with CrossOriginProtection, so the
// proxy must rewrite Origin to match the rewritten Host (changeOrigin only
// rewrites Host). Otherwise requests from LAN access fail its Origin check.
// Dev servers use 28487/28488 so that 18487/18488 stay free for a production
// instance deployed on the same host.
function backendProxy(): ProxyOptions {
  const target = 'http://127.0.0.1:28487';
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
    port: 28488,
    strictPort: true,
    proxy: {
      '/api': backendProxy(),
      '/healthz': backendProxy(),
    },
  },
});
