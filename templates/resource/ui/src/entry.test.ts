/// <reference types="vite/client" />
import { admit } from '@omniviewdev/runtime/ui/testing';
import { expect, test } from 'vitest';

import manifest from '../../plugin.yaml?raw';
import * as entry from './entry.js';

const id = /^id:\s*["']?([^"'\s#]+)/m.exec(manifest)?.[1] ?? '';

// The host runs this check before it draws anything of a plugin. A contribution that fails here does not load.
test('the host admits the contribution', () => {
  const result = admit(entry, id);
  const problems = result.ok ? [] : result.problems;
  // The message is what a report of the failed test shows.
  expect(problems, problems.join('\n')).toEqual([]);
});


// The first page is read in no connection, and so is the entry that opens the list. A `landing` would take its place:
// the app sends every entry that names no connection there.
test('the list can be opened from the sidebar', () => {
  expect(entry.contributionV1).not.toHaveProperty('landing');
});
