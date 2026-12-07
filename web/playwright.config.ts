import { defineConfig } from '@playwright/test';

//   KADDIE_UI_URL            origin of kaddie-ui (a port-forward)
//   KADDIE_ISSUER_URL        the issuer's URL as everyone sees it, https://kaddie-oidc:8443
//   KADDIE_ISSUER_HOST_PORT  the published host port of the issuer container
const issuerPort = process.env.KADDIE_ISSUER_HOST_PORT ?? '';

export default defineConfig({
  testDir: './e2e',
  testMatch: '**/*.spec.ts',
  outputDir: './e2e/.artifacts',
  fullyParallel: false,
  workers: 1,
  retries: 0,
  timeout: 180_000,
  expect: { timeout: 20_000 },
  reporter: [['list']],
  use: {
    baseURL: process.env.KADDIE_UI_URL,
    ignoreHTTPSErrors: true,
    viewport: { width: 1280, height: 900 },
    launchOptions: {
      args: [`--host-resolver-rules=MAP kaddie-oidc 127.0.0.1:${issuerPort}`],
    },
    screenshot: 'only-on-failure',
  },
});
