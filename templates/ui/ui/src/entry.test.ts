import { admit } from '@omniviewdev/runtime/ui/testing';
import { expect, test } from 'vitest';

import * as entry from './entry.js';

// The host runs this check before it draws anything of a plugin. A contribution that fails here does not load.
test('the host admits the contribution', () => {
  expect(admit(entry, 'template-ui')).toMatchObject({ ok: true });
});
