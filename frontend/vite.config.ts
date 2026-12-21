import fs from 'node:fs';
import path from 'node:path';
import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';
import tailwindcss from '@tailwindcss/vite';

/**
 * 仅从进程环境变量或仓库根目录 .env 中读取 CODO_PORT，
 * 绝不把整份 .env 暴露到浏览器客户端包体中。
 */
function resolveBackendPort(): string {
  const envPort = process.env.CODO_PORT?.trim();
  if (envPort && /^\d+$/.test(envPort)) {
    return envPort;
  }

  const rootEnvPath = path.resolve(__dirname, '..', '.env');
  if (fs.existsSync(rootEnvPath)) {
    try {
      const content = fs.readFileSync(rootEnvPath, 'utf-8');
      for (const rawLine of content.split(/\r?\n/)) {
        const line = rawLine.trim();
        if (!line || line.startsWith('#')) continue;
        const eqIdx = line.indexOf('=');
        if (eqIdx === -1) continue;
        const key = line.slice(0, eqIdx).trim();
        if (key === 'CODO_PORT') {
          const val = line.slice(eqIdx + 1).trim().replace(/^["']|["']$/g, '');
          if (/^\d+$/.test(val)) {
            return val;
          }
        }
      }
    } catch {
      // 读取失败时回退默认端口 8080
    }
  }
  return '8080';
}

const backendPort = resolveBackendPort();

export default defineConfig({
  plugins: [react(), tailwindcss()],
  server: {
    host: '127.0.0.1',
    port: 5173,
    strictPort: true,
    proxy: {
      '/api': {
        target: `http://127.0.0.1:${backendPort}`,
        changeOrigin: true,
        ws: true,
      },
    },
  },
});
