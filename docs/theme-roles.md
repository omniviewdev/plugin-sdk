<!-- Generated from the kit role manifest. See the theme authoring guide to regenerate. -->
# Theme color roles

Use these 141 canonical roles as keys in a theme variant's `colors` map (contract 3). See the [theme authoring guide](themes.md) for examples and lint instructions. The consumers below are representative; a role can affect more than one screen or component.

If a variant extends a base, the listed derivation applies when neither the variant nor an ancestor variant set the role explicitly. Built-in palettes include calibrated swatches that a variant inherits until a derivation input changes. For a role with no derivation, the variant inherits its base value. Tint mixes use sRGB, with 24% of the named hue by default (18% for `builtin:solarized-dark`, 22% for `builtin:solarized-light`). A variant with no base must set all roles without a listed default, including derived roles.

## Surface

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `bg-window` | Window chrome behind the work area. | None; inherit or set explicitly. | Host window frame, CodeEditor background compositing |
| `bg-island` | Main work surface inside the window. | None; inherit or set explicitly. | Host work area, InspectorPanel, DataTable |
| `bg-editor` | Editing and code-reading surface. | None; inherit or set explicitly. | CodeEditor, Accessible View |
| `bg-dialog` | Sheet and dialog surface. | None; inherit or set explicitly. | Sheet, host Settings window |
| `bg-inline` | Inset surface embedded in another surface. | None; inherit or set explicitly. | FormControl, LogView, Markdown code spans |
| `bg-popup` | Raised transient surface for menus and panels. | None; inherit or set explicitly. | Menu, Popover, Command Palette |
| `bg-feedback` | Small floating surface for brief feedback. | None; inherit or set explicitly. | TooltipHost, host toasts |

## Text

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `fg` | Primary text and default foreground. | None; inherit or set explicitly. | Text, DataTable, Navigation tree |
| `fg-muted` | Secondary text such as labels and supporting metadata. | None; inherit or set explicitly. | Field, PageHeader, DataTable |
| `fg-secondary` | Low-emphasis marks and nonessential text. | None; inherit or set explicitly. | Notice, Meter, TimeAxis |
| `fg-disabled` | Text in disabled controls. | None; inherit or set explicitly. | Checkbox, Menu, SegmentedControl |
| `fg-editor` | Plain text on the editing surface. | None; inherit or set explicitly. | CodeEditor, Accessible View |
| `fg-over-accent` | Text or marks on a primary accent fill. | None; inherit or set explicitly. | Checkbox, Toggle, DataTable |
| `fg-on-data` | Text or marks on a solid data-color fill. | None; inherit or set explicitly. | Avatar, Meter, SwatchPicker |

## Icon

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `icon` | Default foreground for interface icons. | None; inherit or set explicitly. | IconButton, EmptyState, InspectorPanel |
| `icon-disabled` | Icon foreground for disabled controls. | None; inherit or set explicitly. | Checkbox, SearchField, host navigation buttons |
| `icon-active` | Icon foreground for active controls. | None; inherit or set explicitly. | RailItem, ListFilterBar |

## Border

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `border-subtle` | Quiet divider or boundary between adjacent surfaces. | None; inherit or set explicitly. | DataTable, DiffView, Matrix |
| `border-popup` | Outline of a raised popup or sheet. | None; inherit or set explicitly. | Menu, Popover, Sheet |
| `border-control` | Default outline of an interactive control or a visible plot baseline. | None; inherit or set explicitly. | FormControl, SearchField, Sparkline |
| `border-disabled` | Outline of a disabled control. | None; inherit or set explicitly. | Checkbox, SearchField, Toggle |
| `border-raised` | More prominent outline for an inset or raised element. | None; inherit or set explicitly. | Checkbox, DiffView, ResourceChip |

## Accent

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `accent` | Primary accent for actions and active marks. | None; inherit or set explicitly. | Checkbox, Meter, LevelMeter, Timeline |
| `link` | Foreground of links and link-like actions. | None; inherit or set explicitly. | Link, Markdown, CodeEditor |

## Selection

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `selection-active` | Selection fill while the owning control has focus. | None; inherit or set explicitly. | CodeEditor, DataTable, LogView |
| `selection-inactive` | Selection fill when the owning control is out of focus. | None; inherit or set explicitly. | CodeEditor, DataTable, LogView |

## Tab

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `tab-bg` | Fill behind an active tab. | None; inherit or set explicitly. | Tabs, host Tab Strip, panel tabs |
| `tab-border` | Edge of an active tab. | None; inherit or set explicitly. | Tabs, host Tab Strip, panel tabs |
| `tab-inactive-bg` | Fill behind an inactive tab. | None; inherit or set explicitly. | ThemeGallery workspace preview only |
| `tab-inactive-border` | Edge of an inactive tab. | None; inherit or set explicitly. | ThemeGallery workspace preview only |

## Segment

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `segment-bg` | Background of a segmented control. | None; inherit or set explicitly. | SegmentedControl, LogView |
| `segment-border` | Border and separators of a segmented control. | None; inherit or set explicitly. | SegmentedControl, LogView |
| `segment-focused-bg` | Fill of the focused segment. | None; inherit or set explicitly. | SegmentedControl, LogView |

## State

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `hover-row` | Overlay for a row under the pointer. | None; inherit or set explicitly. | DataTable, ListRows, navigation tree |
| `hover-toolbar` | Overlay for a toolbar control under the pointer. | None; inherit or set explicitly. | SearchField, RailItem, host Status Bar |
| `pressed` | Overlay for a control while pressed. | None; inherit or set explicitly. | Host navigation buttons, Status Bar, Command Palette trigger |

## Severity

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `success-fg` | Foreground for positive feedback and measurements. | None; inherit or set explicitly. | Badge, Chip, Meter |
| `warning-fg` | Foreground for cautionary feedback and measurements. | None; inherit or set explicitly. | Badge, Field, Meter |
| `error-fg` | Foreground for destructive actions and error feedback. | None; inherit or set explicitly. | ConfirmDialog, Field, Menu |
| `info-bg` | Surface fill of informational feedback. | None; inherit or set explicitly. | Notice, Badge, Chip |
| `info-border` | Outline of informational feedback. | None; inherit or set explicitly. | Notice, Badge, Chip |
| `warning-bg` | Surface fill of cautionary feedback. | None; inherit or set explicitly. | Notice, Badge, LogView |
| `warning-border` | Outline of cautionary feedback. | None; inherit or set explicitly. | Notice, Badge, ResourceCard |
| `error-bg` | Surface fill of error feedback. | None; inherit or set explicitly. | Notice, Badge, DataView |
| `error-border` | Outline of error feedback. | None; inherit or set explicitly. | Notice, Badge, ResourceCard |
| `success-bg` | Surface fill of positive feedback. | None; inherit or set explicitly. | Notice, Badge, Chip |
| `success-border` | Outline of positive feedback. | None; inherit or set explicitly. | Notice, Badge, Chip |
| `error-control` | Focus ring on a control with an error. | None; inherit or set explicitly. | FormControl, SearchField, ValuePicker |
| `error-control-inactive` | Unfocused control border when validation fails. | None; inherit or set explicitly. | FormControl, SearchField, ValuePicker |
| `warning-control` | Focus ring on a control with a warning. | None; inherit or set explicitly. | FormControl, ValuePicker |
| `warning-control-inactive` | Unfocused control border when validation warns. | None; inherit or set explicitly. | FormControl, ValuePicker |
| `progress-track` | Unfilled portion of a progress or measurement indicator. | None; inherit or set explicitly. | ProgressBar, Meter, Slider |

## Syntax

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `syntax-keyword` | Language keywords. | None; inherit or set explicitly. | CodeEditor |
| `syntax-string` | String literals. | None; inherit or set explicitly. | CodeEditor |
| `syntax-number` | Numeric literals. | None; inherit or set explicitly. | CodeEditor |
| `syntax-comment` | Comments. | None; inherit or set explicitly. | CodeEditor |
| `syntax-function` | Function names. | None; inherit or set explicitly. | CodeEditor |
| `syntax-key` | Field or property keys. | None; inherit or set explicitly. | CodeEditor |
| `syntax-type` | Type names. | None; inherit or set explicitly. | CodeEditor |
| `syntax-variable` | Variable names. | None; inherit or set explicitly. | CodeEditor |
| `syntax-annotation` | Annotations or decorators. | None; inherit or set explicitly. | CodeEditor |
| `syntax-operator` | Operators and other tokens a language maps to this role. | None; inherit or set explicitly. | CodeEditor |

## Glyph

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `icon-info` | Artwork ink for the information glyph. | None; inherit or set explicitly. | ThemeGallery information glyph; derived status-info paint |
| `icon-success` | Artwork ink for success and play glyphs. | None; inherit or set explicitly. | Icon, editor gutter; derived status-healthy and status-running paint |
| `icon-warning` | Artwork ink for the warning glyph. | None; inherit or set explicitly. | Editor gutter; derived status-attention paint |
| `icon-warning-mark` | Contrasting mark inside a filled warning glyph. | None; inherit or set explicitly. | Icon, GraphCanvas |
| `icon-error` | Artwork ink for the error glyph. | None; inherit or set explicitly. | Editor gutter; derived status-error paint |
| `icon-chevron` | Artwork ink for chevrons and disclosure arrows. | None; inherit or set explicitly. | Icon, GraphCanvas |
| `icon-help` | Artwork ink for the help glyph. | None; inherit or set explicitly. | ThemeGallery help glyph only |

## Brand

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `brand-orange` | Orange identity hue for plugins and resources. | None; inherit or set explicitly. | KindTile, PluginIcon, host navigation tree |
| `brand-green` | Green identity hue for plugins and resources. | None; inherit or set explicitly. | KindTile, PluginIcon, host navigation tree |
| `brand-blue` | Blue identity hue for plugins and resources. | None; inherit or set explicitly. | KindTile, PluginIcon, host navigation tree |
| `brand-purple` | Purple identity hue for plugins and resources. | None; inherit or set explicitly. | KindTile, PluginIcon, host navigation tree |
| `brand-pink` | Pink identity hue for plugins and resources. | None; inherit or set explicitly. | KindTile, PluginIcon, host navigation tree |
| `brand-red` | Red identity hue for plugins and resources. | None; inherit or set explicitly. | KindTile, PluginIcon, host navigation tree |
| `brand-teal` | Teal identity hue for plugins and resources. | None; inherit or set explicitly. | KindTile, PluginIcon, host navigation tree |

## Tint

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `tint-blue` | Surface tint for the blue data hue. | Mix `data-blue` over `bg-island`. | Avatar, GraphCanvas, SwatchPicker |
| `tint-green` | Surface tint for the green data hue. | Mix `data-green` over `bg-island`. | Avatar, GraphCanvas, SwatchPicker |
| `tint-amber` | Surface tint for the amber data hue. | Mix `data-amber` over `bg-island`. | Avatar, GraphCanvas, SwatchPicker |
| `tint-red` | Surface tint for the red data hue. | Mix `data-red` over `bg-island`. | Avatar, GraphCanvas, SwatchPicker |
| `tint-purple` | Surface tint for the purple data hue. | Mix `data-purple` over `bg-island`. | Avatar, GraphCanvas, SwatchPicker |
| `tint-cyan` | Surface tint for the cyan data hue. | Mix `data-cyan` over `bg-island`. | Avatar, GraphCanvas, SwatchPicker |
| `tint-gray` | Surface tint for the gray data hue. | Mix `data-gray` over `bg-island`. | Avatar, GraphCanvas, SwatchPicker |

## Focus

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `focus-ring` | Visible outer edge of a keyboard focus indicator. | Copy `accent`. | FormControl, Button, GraphCanvas, host Tab Strip |
| `focus-ring-inner` | Inner separation between a focused control and its outer ring. | Copy `bg-island`. | FormControl, NumberInput, SearchField, ValuePicker |

## Terminal

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `terminal-bg` | Default terminal canvas background. | Copy `bg-editor`. | Host terminal emulator |
| `terminal-fg` | Default terminal text foreground. | Copy `fg-editor`. | Host terminal emulator |
| `terminal-cursor` | Terminal cursor color. | Copy `fg-editor`. | Host terminal emulator |
| `terminal-cursor-accent` | Character color beneath a block cursor. | Copy `bg-editor`. | Host terminal emulator |
| `terminal-selection` | Selection fill in a focused terminal. | Copy `selection-active`. | Host terminal emulator |
| `terminal-selection-inactive` | Selection fill in an unfocused terminal. | Copy `selection-inactive`. | Host terminal emulator |
| `ansi-black` | ANSI palette color 0 (black). | Copy `fg-disabled`. | Host terminal emulator |
| `ansi-red` | ANSI palette color 1 (red). | Copy `error-fg`. | Host terminal emulator, LogView |
| `ansi-green` | ANSI palette color 2 (green). | Copy `success-fg`. | Host terminal emulator, LogView |
| `ansi-yellow` | ANSI palette color 3 (yellow). | Copy `warning-fg`. | Host terminal emulator, LogView |
| `ansi-blue` | ANSI palette color 4 (blue). | Copy `link`. | Host terminal emulator, LogView |
| `ansi-magenta` | ANSI palette color 5 (magenta). | Copy `data-purple`. | Host terminal emulator, LogView |
| `ansi-cyan` | ANSI palette color 6 (cyan). | Copy `data-cyan`. | Host terminal emulator, LogView |
| `ansi-white` | ANSI palette color 7 (white). | Copy `fg-editor`. | Host terminal emulator |
| `ansi-bright-black` | ANSI palette color 8 (bright black). | Copy `fg-muted`. | Host terminal emulator, LogView |
| `ansi-bright-red` | ANSI palette color 9 (bright red). | Copy `error-fg`. | Host terminal emulator, LogView |
| `ansi-bright-green` | ANSI palette color 10 (bright green). | Copy `success-fg`. | Host terminal emulator, LogView |
| `ansi-bright-yellow` | ANSI palette color 11 (bright yellow). | Copy `warning-fg`. | Host terminal emulator, LogView |
| `ansi-bright-blue` | ANSI palette color 12 (bright blue). | Copy `link`. | Host terminal emulator, LogView |
| `ansi-bright-magenta` | ANSI palette color 13 (bright magenta). | Copy `data-purple`. | Host terminal emulator, LogView |
| `ansi-bright-cyan` | ANSI palette color 14 (bright cyan). | Copy `data-cyan`. | Host terminal emulator, LogView |
| `ansi-bright-white` | ANSI palette color 15 (bright white). | Copy `fg`. | Host terminal emulator |

## Status

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `status-healthy` | Glyph ink for a healthy or successful state. | Copy `icon-success`. | Status, GraphCanvas |
| `status-healthy-tint` | Background behind a healthy status glyph. | Copy `tint-green`. | Status, GraphCanvas |
| `status-running` | Glyph ink for an active or running state. | Copy `icon-success`. | Status, GraphCanvas |
| `status-running-tint` | Interior and background of a running status glyph. | Copy `tint-green`. | Status, Badge |
| `status-progress` | Glyph ink for a state that is in progress. | Copy `icon`. | Status |
| `status-progress-tint` | Background behind an in-progress status glyph. | Copy `tint-gray`. | Status |
| `status-attention` | Glyph ink for a state that needs attention. | Copy `icon-warning`. | Status, GraphCanvas |
| `status-attention-tint` | Background behind a needs-attention status glyph. | Copy `tint-amber`. | Status, GraphCanvas |
| `status-error` | Glyph ink for a failed or error state. | Copy `icon-error`. | Status, GraphCanvas, ProblemList |
| `status-error-tint` | Background behind an error status glyph. | Copy `tint-red`. | Status, GraphCanvas |
| `status-stopped` | Glyph ink for a stopped state. | Copy `icon`. | Status |
| `status-stopped-tint` | Background behind a stopped status glyph. | Copy `tint-gray`. | Status |
| `status-info` | Glyph ink for an informational state. | Copy `icon-info`. | Status, GraphCanvas, Notice |
| `status-info-tint` | Background behind an informational status glyph. | Copy `tint-blue`. | Status |

## Data

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `data-blue` | Blue data-series and category hue. | Copy `link`. | Avatar, GraphCanvas, Sparkline |
| `data-green` | Green data-series and category hue. | Copy `success-fg`. | Avatar, GraphCanvas, Sparkline |
| `data-amber` | Amber data-series and category hue. | Copy `warning-fg`. | Avatar, GraphCanvas, Sparkline |
| `data-red` | Red data-series and category hue. | Copy `error-fg`. | Avatar, GraphCanvas, Sparkline |
| `data-purple` | Purple data-series and category hue. | None; inherit or set explicitly. | Avatar, GraphCanvas, Sparkline |
| `data-cyan` | Cyan data-series and category hue. | None; inherit or set explicitly. | Avatar, GraphCanvas, Sparkline |
| `data-gray` | Neutral gray data-series and category hue. | Copy `fg-muted`. | Avatar, GraphCanvas, Sparkline |
| `chart-grid` | Chart grid lines and guides. | Copy `border-subtle`. | Timeline |
| `chart-axis` | Chart axis labels and marks. | Copy `fg-muted`. | Timeline, TimeAxis |

## Graph

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `graph-canvas` | Background of the live graph canvas. | Copy `bg-island`. | GraphCanvas |
| `graph-canvas-past` | Canvas background while viewing graph history. | Copy `bg-inline`. | GraphCanvas |
| `graph-edge` | Stroke for ordinary graph links. | Copy `fg-secondary`. | GraphCanvas |
| `graph-edge-weak` | Stroke for de-emphasized graph links. | Copy `border-raised`. | GraphCanvas |
| `graph-ring` | Outline around a graph node. | Copy `border-control`. | GraphCanvas |
| `graph-selected` | Outline for a selected graph node. | Copy `accent`. | GraphCanvas |

## Diff

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `diff-added-bg` | Line fill behind added content. | Copy `success-bg`. | DiffView, ThemeGallery diff sample, CodeEditor |
| `diff-removed-bg` | Line fill behind removed content. | Copy `error-bg`. | DiffView, ThemeGallery diff sample, CodeEditor |
| `diff-added-fg` | Line text for added content. | Copy `success-fg`. | DiffView, ThemeGallery diff sample |
| `diff-removed-fg` | Line text for removed content. | Copy `error-fg`. | DiffView, ThemeGallery diff sample |

## Elevation

| Role | Description | Derivation | Example consumers |
| --- | --- | --- | --- |
| `shadow-color` | Ink for popup and tooltip shadows. The kit keeps their size and fade fixed. | Defaults to `#000000` when no base or override sets it. | Menus, dialogs, tooltips, ThemeGallery |
