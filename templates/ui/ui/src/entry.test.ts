/// <reference types="vite/client" />
import { admit } from '@omniviewdev/runtime/ui/testing';
import { expect, test } from 'vitest';

import manifest from '../../plugin.yaml?raw';
import * as entry from './entry.js';
import descriptor from './extension.js';

const id = /^id:\s*["']?([^"'\s#]+)/m.exec(manifest)?.[1] ?? '';

// The host runs this check before it draws anything of a plugin. A contribution that fails here does not load.
test('the host admits the contribution', () => {
  const result = admit(entry, id);
  const problems = result.ok ? [] : result.problems;
  // The message is what a report of the failed test shows.
  expect(problems, problems.join('\n')).toEqual([]);
});

test('src/extension.ts has the id of plugin.yaml', () => {
  expect(descriptor.id, 'the id in definePlugin of src/extension.ts is not the id in ../plugin.yaml').toBe(id);
});
