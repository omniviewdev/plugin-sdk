import { defineConfig } from 'vitest/config';

// A file of its own, so that a test runs without the build rules of vite.config.ts.
export default defineConfig({ test: { environment: 'node' } });
