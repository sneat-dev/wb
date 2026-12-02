// @ts-check
import { defineConfig } from 'astro/config';

export default defineConfig({
  site: 'https://sneat.dev',
  base: '/workbench',
  trailingSlash: 'always',
  build: { format: 'directory' },
});
