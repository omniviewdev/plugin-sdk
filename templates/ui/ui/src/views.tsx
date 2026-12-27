import { Text } from '@omniviewdev/kit';
import type { ViewProps } from '@omniviewdev/runtime/ui/extensions/v2';

import type plugin from './extension.js';
import { NOTES } from './notes.js';

type Offers = typeof plugin.offers;

function Note({ input }: ViewProps<Offers['note']>) {
  const note = NOTES.find((candidate) => candidate.name === input.name);
  return <Text as="p">{note ? `${note.owner}: ${note.text}` : 'There is no note for this Deployment.'}</Text>;
}

export { Note as note };
