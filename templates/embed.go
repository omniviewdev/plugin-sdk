// Package templates holds the plugin templates that ov writes a new plugin from.
package templates

import "embed"

// UI is the template of a plugin that is only UI, under "ui/". The files are named one by one and never as a folder: a
// template that was built in place holds node_modules and dist, which must not be part of ov.
//
//go:embed ui/plugin.yaml
//go:embed ui/ui/.gitignore ui/ui/package.json ui/ui/pnpm-workspace.yaml
//go:embed ui/ui/tsconfig.json ui/ui/vite.config.ts ui/ui/vitest.config.ts
//go:embed ui/ui/src/entry.test.ts ui/ui/src/entry.ts ui/ui/src/extension.ts
//go:embed ui/ui/src/notes.ts ui/ui/src/page.tsx ui/ui/src/views.tsx
var UI embed.FS
