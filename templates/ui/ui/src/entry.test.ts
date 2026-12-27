/// <reference types="vite/client" />
import { admit, wordyLabels } from '@omniviewdev/runtime/ui/testing';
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

// A label or a title of more than four words, or a tip of more than three, is a sentence where a name belongs: shorten
// it, or, when it is the name of a kind, list it in `names`. Only the words that are data are read. What a hook or a
// component makes is not: a test of its page uses `expectNoProse`.
test('the labels of the contribution are short', () => {
  expect(wordyLabels(entry.contributionV1)).toEqual([]);
});

test('src/extension.ts has the id of plugin.yaml', () => {
  expect(descriptor.id, 'the id in definePlugin of src/extension.ts is not the id in ../plugin.yaml').toBe(id);
});
