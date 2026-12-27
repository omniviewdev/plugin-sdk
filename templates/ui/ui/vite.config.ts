import { omniviewBundleV1 } from '@omniviewdev/vite-plugin';
import { defineConfig } from 'vite';

// The build rules of a plugin are the host's: this one call makes what the host loads, and refuses what it would refuse.
export default defineConfig({ plugins: [omniviewBundleV1()] });
