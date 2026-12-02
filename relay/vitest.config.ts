import { defineConfig } from 'vitest/config';
import { cloudflareTest } from '@cloudflare/vitest-pool-workers';

// Everything runs inside workerd (miniflare). No account, no network.
export default defineConfig({
  plugins: [
    cloudflareTest({
      main: './src/index.ts',
      wrangler: { configPath: './wrangler.test.toml' },
    }),
  ],
  test: { include: ['test/**/*.test.ts'] },
});
