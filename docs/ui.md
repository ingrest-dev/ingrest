# UI rules

The one source of UI rules for `web/`.

Stack: React 19, shadcn/ui style `base-nova` on Base UI, Tailwind CSS 4, Lucide icons, TanStack Query and Router, i18next (en, ru).

Rule zero: fix the layer below, not the page. If a page needs a class override to look right, the kit component is missing or wrong. If a rule here fights the task, say so and get the owner's sign-off before breaking it.

## Layers

| Layer | Path | Rule |
| --- | --- | --- |
| Stock | `web/src/components/ui/` | Written by `shadcn@4.23.0 add` (list in `web/components.json`). Never edited by hand: the next update wipes any change. Not linted, not formatted. |
| Kit | `web/src/components/kit/` | Our components. Either a thin wrapper that composes stock parts and adds behaviour (no copied stock markup), or our own component on Base UI or plain elements. Each sets `data-slot`, takes `className`, merges it with `cn`. |
| Blocks | `web/src/components/*.tsx`, `components/shell/` | Shared app blocks built from stock and kit: `PageHeader`, `ListCard`, `FormSection`, `FormActions` (Cancel + submit of a sheet or dialog form), `SettingRow`, `FeatureOffCard` (card of a feature that is off: icon, text, muted note or prerequisite, Turn on action; open the plan through `usePlanToggle`), `KpiStrip` (the only counter strip: one card, 2 columns on phones, `dense` in sheets, `pending` placeholders; chart tiles on Dashboard, Metrics and container sheets are deliberate exceptions), `FactGrid` (label and value facts under a sheet header), `EmptyRow`, `SkeletonRows` (loading placeholder of a list: `count`, wrapper `className`, `row` height), `SegmentBar`, `SegmentedControl`, `FamilyControl` (IP versions), `ListenPicker` (interfaces or addresses to listen on), `InterfaceInput` (one interface), `ChoiceTile`, `LanguageSelect` and `ThemeSelect`, `SearchSelect`, `SearchInput` (list filter: search icon + input, `onValueChange`; width via `className`), `SuggestInput`, `SourceTags`, `SideTabs`, `SectionNav` (with `SectionMark` for error, dirty, drift, ok and off dots; items take `heading`, `hint`, `disabled` + `title`), `EntityLayout` (section column + scrolling main of an entity page), `EntitySwitcher` (jump to a sibling entity, keeps `#hash`), `EntityHeader` (title, badges, subtitle, actions, facts row), `EntityFallback` (loading, error and not-found states of an entity page with the page padding), `StickyApplyBar`, `FormFooter`, `NameSheet` (rename sheet: one name field, save locked while empty or unchanged), `ConfirmDialog`, `DiffReviewDialog` (diff of a pending apply: title, hint, notes, Apply; Cancel locked while busy; state from `useDiffReview` in `composables/diffReview.ts`: dry run, review, apply, sudo cancel keeps the review), `JobDialog` (progress of a started job: title, hint, job log, Close), `PlanDialog` (dry-run plan of a host change: blockers, changes, notes, then the job log), `Held`. |
| Pages | `web/src/pages/`, `components/<area>/` | Import stock from `@/components/ui/*` unless `@/components/kit/<same name>` exists, then always the kit one. |

Kit today: `select` (Select collects `SelectItem` labels into `items`; `SelectItem hint` is a muted mark shown in the list only, never in the trigger, so marks like current or default go there instead of a span in the children; `SelectContent` grows past the trigger to fit the widest item; `SelectContent empty`), `tabs` (held tabs via `useHeld`, arrow keys activate), `dialog` (bottom drawer on phones; `DialogContent top` keeps a confirm such as sudo above every open sheet or dialog), `sheet-layout` (`SheetBody`, `SheetSection`), `link-button` (router link styled as a button, keeps link semantics), `toggle` (pressed state for on/off buttons: log timestamps, side panels, secret marks; adds square `icon`, `icon-sm`, `icon-xs` sizes), `inverse-button` (buttons on an inverted `bg-primary` bar: `StickyApplyBar`, selection bars; `solid`, `outline`, `ghost`), `picker-button` (outline trigger that opens a list and reads like a field: regular weight, value and chevron at the edges, `mono`), `chip` (24 px value chip, `selected`), `count-badge` (solid unread or firing count on a nav icon or at a row end, nothing at 0), `text-button` (inline text action, inherits font size; `muted`), `row-button` (hit area of a whole row, step, crumb or nav item: inset focus ring, `text-left`, layout from the call site), `spinner` (button spinner that opens room or swaps), `alert` and `badge` (add `warning`; `ErrorAlert` is the plain error alert; badge aliases `danger`, `muted`; kit `AlertAction` takes its own grid column instead of the stock absolute corner, so buttons of any width and count fit next to the text), `tile` (clickable card surface through `render`), `table` (`TableSortHead`: sort by a column header, `aria-sort`, arrow on the active column only), `anchored-popover` (popover anchored to an input), `command` (palette on Base UI Autocomplete), `tags-input`, `code-block/`.

- A missing look or behaviour that repeats goes into kit, not into stock and not into a page. A look that belongs to one feature stays in that feature's component.
- No Radix and no cmdk: both pull Radix. New pieces build on `@base-ui/react`.
- Toasts are the stock shadcn `toast` (Base UI, stacked) and go through `web/src/composables/feedback.ts` only: `notifySuccess`, `notifyError`, `notifyWarning`, `notifyInfo`, `notifyAction`, and `notifyCheck` for a check whose loading toast turns into its result. A result of a button in a list row is a toast, not a line under the row. `ui-lint` refuses other uses of the `toast` manager.
- A new kit component or variant goes on the `/ui` page (`pages/UiPage.tsx`) in the same commit.

## Exemplars

Copy the shape of these files:

- `web/src/components/kit/select.tsx`: a kit wrapper. It re-exports the stock parts unchanged and replaces only the two it extends (`Select`, `SelectContent`); no stock markup is copied.
- `web/src/components/kit/sheet-layout.tsx`: an own kit component. Each part sets `data-slot`, takes `className` last through `cn`, spreads the rest of its props; optional slots (`title`, `description`, `action`) are props.
- `web/src/components/ListCard.tsx` with `web/src/components/FormSection.tsx`: a block. The title sits above the card, `FormSection` composes `ListCard` instead of repeating it.
- `web/src/pages/DatabaseInstancePage.tsx`: an entity page on the section column template. `EntityLayout` with back link, `EntitySwitcher` and `SectionNav` groups; `EntityHeader` with version badge, state, facts and actions; each section a `ListCard` whose title carries the count or the component badges and whose action holds the section buttons.
- `web/src/pages/DeployAppPage.tsx`: an entity page with settings sections on the same template; its draft handling is the pattern: settings sections share one draft (`components/deploy/editor.tsx`) saved through `StickyApplyBar`; the same field components serve the create wizard (`AppSheet`).
- `web/src/pages/NetworksPage.tsx` with `web/src/components/containers/NetworkSheet.tsx`: a list page. `PageHeader`, one table, row details in a right sheet keyed by `?n=<id>`, a facts strip, `SheetSection` lists, Delete in the "…" menu behind `ConfirmDialog`. (Their `Badge className="text-foreground/80"` is known lint debt, not the pattern.)

## Tokens

`web/src/style.css` is the source: the stock Neutral palette verbatim (oklch, `:root` and `.dark`) plus additive tokens for what stock lacks. Stock names are never redefined.

- Neutral first: `background`, `card`, `popover`, `foreground`, `muted`/`muted-foreground`, `accent`, `border`, `input`, `ring`, `primary` (near black in light, near white in dark).
- Additive: `success`, `warning`, `warning-fg`, `warning-bg`, `warning-border`, `info`, `destructive-fg`, `destructive-bg`, `destructive-border`, `terminal`, `terminal-foreground`, `syn-*` (code colors), `font-mono` (Geist Mono).
- Hue means state, on icons, dots and badges; text stays `foreground` or `muted-foreground`. One red: delete and error only, never decoration.
- Never the Tailwind palette (`bg-red-500`, `text-neutral-400`, `bg-white`) and never raw values (`[#e7000b]`, `rgba(...)`) outside `components/ui`. Exception: `bg-white` behind a QR code.
- Radius: the stock scale (`rounded-sm` to `rounded-xl`), as the primitives set it. Cards have a 1 px ring and no shadow.
- Spacing and sizes: the Tailwind scale. Arbitrary values only for layout widths, max-widths and grid templates (`w-[…]`, `max-w-[…]`, `grid-cols-[…]`, sheet and dialog widths).
- Utilities in `style.css`: `choice`/`choice-on` (selectable tiles), `item-on` (selected list item), `scroll-fade-x/y`, `scrollbar-thin`, `page-in`, `fade-in`.

## Type

Stock Tailwind scale only, as Nova sets it. The panel was first written for Mira (12 px text, 28 px controls); Nova is 14 px and 32 px, so never shrink a Nova part back to Mira sizes.

| Use | Class |
| --- | --- |
| Body, rows, tables, controls, menu items | `text-sm` (set by the primitive where there is one) |
| Descriptions, hints, empty states, dialog and card text | `text-sm` muted, as stock `FieldDescription`/`CardDescription`/`EmptyDescription` set it |
| Secondary values inside a row (time, size, counts next to a name), badges, kbd, the status bar under a list (`border-t`: count, size, a short note), a meta line of facts joined by ` · ` (size, date, duration) | `text-xs` |
| A notice strip over a list (zone, read-only, sudo) | `text-sm`, icon `size-4` |
| Section titles, sheet section titles, page subtitle | `text-sm` (`font-semibold` for titles) |
| Title of a centered empty or setup card | `text-sm font-semibold` (stock `EmptyTitle`) |
| Stat values in KPI tiles | `text-xl` to `text-2xl` |
| Page title | `text-2xl font-semibold` (set by `PageHeader`) |

- Never `text-[Npx]` or `[font-size:…]`, and none of the removed tokens `text-3xs`, `text-2xs`, `text-body`, `text-lead`, `text-metric`.
- Field text size is not a class: the primitive sets it, so fields match everywhere.
- `text-xs` never sits on a whole paragraph, a hint under a field or a control label; a text that a person must read to decide is `text-sm`.
- Mono (`font-mono`) only for paths, addresses, commands, ids, hashes. It is allowed on primitives (`Input`, `Badge`, `SheetTitle`).

## Page

- `PageHeader`: title, one-line muted subtitle, actions on the right (they wrap under the title on narrow screens). At most one primary (`default`) button; the rest are `outline`.
- The sidebar holds daily pages and section entries; everything else is a section tab, the node switcher, the user menu or the command palette. New pages go there first.
- Pages with `SectionTabs` keep their page header; its title is the tab's subject. Tabs show on the listed paths only, not on detail pages under them.
- Vertical rhythm: `gap-6` between header, KPI strip, filters and sections; `gap-2` from a section title to its card.
- One data table per page. Several collections go to line tabs with counts (`#hash`); the header action follows the active tab. Only the dashboard stacks several lists; settings tabs may stack several setting cards.
- Row details open in a right sheet with `?<key>=<id>` in the URL, never in a side panel next to the table.
- Sections side by side use `ListCard subgrid` inside `grid xl:grid-cols-2 xl:gap-y-2`, so titles and cards line up whatever the description length. Two-column layouts use the dashboard grid (`2fr/1fr`, `gap-6`); never two unrelated lone cards with an empty third column. Narrow lists go in a multi-column grid, not full width with an empty middle.
- A page's own settings: a header `Settings` button (`outline`) opens a right sheet. Several independent blocks: a 920 px sheet with a vertical section nav (`VulnSettingsSheet`, `?settings=<section>`), each block a `SheetSection` with its own `FormFooter bare` that saves only its fields. A left section nav is for two cases only: sidebar-level settings areas (`SideTabs`, items may carry a `group` heading, shown from `md`) and detail pages of an entity with many sections (built on `SectionNav`, see the entity page template below). Settings that belong to another area live there; settings shared across features (the AI provider) and the server-wide ones live in Settings, grouped Account, Panel, Server, Docker. One-off actions over a page's data open a sheet from the header (Disk cleanup), not a tab.
- Entity page template (the section column): the route is `/<area>/$id` with `bleed: true` and the page renders `EntityLayout`. On desktop a 248 px column runs the full height under the app header with a right border and its own scroll; `main` is the only other scroll container and keeps the page padding, so `StickyApplyBar` and sticky parts work inside it. On phones the column becomes a block on top and the section nav a scrolling strip.
  - Column, top to bottom: a muted back link to the list ("All instances"), `EntitySwitcher` when siblings are worth jumping between (it keeps `#hash` and drops `?settings`), then `SectionNav`. Group sections with `heading` (a muted `text-xs` label on desktop, a divider on phones); a section that names its technology shows it as `hint` (mono, muted). A section that does not apply to this entity right now (managed only, not on a standby) stays in the list `disabled` with a `title` that says why; a section that the entity's kind or setup rules out (a stream site, a redirect, a site without a folder, a preview app) is left out. Either way its `#hash` falls back to the first section. Status of a part shows as a `SectionMark` dot.
  - Main: `EntityHeader` (name, `StatusBadge` or a version badge with a dot, muted state, subtitle, actions on the right with Delete last in the "…" menu, then a facts row of label and value), entity alerts, then the section as one `ListCard`: title with the count, or for a part its `icon`, title, tech `Badge` (mono) and `StatusBadge`, a one-line description; the section buttons go to `action`, a part adds an outline `Configure` that opens its settings sheet tab.
  - The section is in `#hash`; Overview comes first when the entity has an overview, otherwise the main collection does (Databases). Settings sections, if any, hold one draft saved through `StickyApplyBar`, mark unsaved or invalid sections with a dot and guard leaving with `useLeaveGuard`.
  - Lists that lead to such pages are one table whose rows link to `/<area>/<id>` and end with a chevron; part states show as small `Badge`s with a `StatusDot` (`danger` when failing).
  - Current pages: Databases (`DatabaseInstancePage`), Sites (`SiteEditPage`: Activity, Settings, Files) and Deploy (`DeployAppPage`: Activity, Settings; a preview's back link and switcher point at its app and its sibling previews). The not-loaded states render `EntityFallback`.

## Section

- A section is a title above a card: `ListCard` (`title`, `description`, `action`) or `FormSection` (the same plus a padded body, `bodyClass`, `footer`). This applies everywhere, forms included.
- No `CardHeader`/`CardTitle` in page content, except KPI and dashboard stat tiles.
- One card level only. Inside a card use rows with dividers, `Item`, or a plain sub-heading with fields under it; sub-groups inside a row are separated by `border-t pt-4`, never a nested bordered box.
- Lists inside a form section (upstreams, paths) are rows divided by `divide-y` with `bodyClass="gap-0 p-0 divide-y"`.
- Table cells own their padding; never add `py-*` to cells or wrappers inside them.
- A card row that ends with a button keeps the same gap on the right as above and below the button (`py-2.5 pr-2.5 pl-4` with an `sm` button), so the button corner sits concentric with the card corner.
- A state shows as `StatusBadge` (`tone` ok, warn, err, off, busy as for `StatusDot`) in lists, headers and sheets alike, never coloured text, an icon with text or a home-made pill. A table with a status column has no dot before the name; a table without one keeps the dot.
- `StatusBadge` always has its `StatusDot` (pulse for busy). Fill only where attention is needed: `warn` and `err` are tinted, `ok`, `off` and `busy` outline with neutral text. Details after the word (exit code, signal, version, lag) go to `detail`, muted mono.
- Attributes are not states: severity, kind, scope, an event action or rule verdict, `system`, `sudo` are plain `Badge`s without a dot (`toneBadge` maps a tone to a variant).
- Tables follow `SitesPage`: status dot before the name, name `font-medium` with a muted `text-xs` second line, other values `text-xs` on one line (kit `TableCell` makes every column after the first `text-xs`; a name column behind a checkbox or handle column passes `text-sm`), no row borders or cell padding of their own, copy by clicking the value. Kit cells pad the first and last column (`pl-4`/`pr-4`); the only own paddings are `pr-3` on a last column of icon actions, `pl-3.5` or `pr-0` on a checkbox or drag-handle column and `px-4` on a full-width `colSpan` row.
- Stacked usage bars use `SegmentBar` (`parts`, optional `legend`, `total`).
- No rows of dashes: show a value only where it exists.

## Rows and forms

- Settings rows: `SettingRow` (label and muted hint on the left, control on the right), divided inside one card. Its control keeps the default size (32 px), like every control in a form; a `SettingRow` is not a list row.
- Field grids: stock `Field`/`FieldLabel`/`FieldDescription`/`FieldError`; label above the control, `gap-4` between fields, `grid-cols-2` on desktop for short fields, full width for long ones.
- Optional details collapse under a `Collapsible` row inside the same card.
- Language and theme are always dropdowns: `LanguageSelect` and `ThemeSelect`, or a radio submenu in a menu. Languages show their own name only, no flags or country marks, so new languages fit without a redesign.
- Choice of a kind, source or action: `ChoiceTile` (icon, label, one-line hint, `ChoiceMark`) inside `ChoiceGroup`, a radio group: one value, arrow keys, `aria-checked`. Tiles never narrower than about 150 px: 2 columns in dialogs, up to 3 in sheets.
- More than about eight kinds (backup storage providers): a searchable picker instead, `PickerButton` + `Popover` + kit `Command` with `CommandGroup` per family, two-line items (name, muted hint), capability `Badge`s on the right, a `Check` on the current one. Pattern: `components/backups/ProviderPicker.tsx`.
- Save and discard: `StickyApplyBar` for multi-section drafts; a single-card form uses `FormFooter` (Save `default`, Cancel `ghost`, both size `default`, right aligned; Cancel shows only while dirty). Edge blocks reviewed in a diff pass `saveLabel` "Check and apply", `cancelLabel` "Discard" and extra locks through `disabled`.
- Buttons in a form that do not submit are `type="button"`, so Enter submits the form.

## Choosing from a list

- `Select` (kit) for a short fixed list. A server-fed `Select` with no fixed option never opens empty: with no data render a `FieldDescription` in its place that says why and what to do (`LogStorageDialog`, `InstallSheet`, `PgRestoreSheet`); where text does not fit, pass `empty` to `SelectContent`. `SelectContent` shows `common.noOptions` by itself only as the last resort.
- `SearchSelect` (stock Base UI `Combobox` that looks like a `Select`) for server data that can grow: users, certificates, upstreams, networks, backup sets, containers.
- `SearchMultiSelect` (the same with `multiple` and chips in the field) for many values from such a list: sites, databases. Only listed values; a saved value that left the list stays as its id.
- `SuggestInput` for a free value with hints: the typed text stays the value. `SourceTags` / `TagsInput` for many values where some come from a catalog.
- Pickers and the palette use kit `Command`; empty results use `CommandEmpty`.
- No native `<datalist>`.
- IP versions: `FamilyControl` (`any`, `ipv4`, `ipv6`: "IPv4 + IPv6", "IPv4", "IPv6"); in text `familyLabel` or `familyName` from `@/lib/family`. Every API takes the same `any|ipv4|ipv6`.
- Where something listens: `ListenPicker`, by interface (panel port, public port) or by address (sshd, site addresses), with `family` + `onFamilyChange` for the versions on top. An explicit "All" row, collapsed to one line "All interfaces · Change" while all is chosen; rows show the name, a kind badge (not for physical), "down" and muted addresses. A chosen value the host no longer has stays as a row marked not on this server, so it can be removed. A family change drops addresses of the other version. Sites use `noAll` (public is the select above) and `custom` for addresses not on the host yet.
- One interface (firewall rule, port forward): `InterfaceInput`, suggestions from the node's interfaces, a typed name stays (an interface that is not up yet). No plain `Input` for an interface.

## Buttons

Heights follow Nova: `lg` h-9, `default` h-8, `sm` h-7 (stock 12.8 px text, kept on purpose), `xs` h-6; `icon-lg`/`icon`/`icon-sm`/`icon-xs` are the square versions. Icons take the size the button sets; do not pass `size-*` to them.

| Where | Size | Variant |
| --- | --- | --- |
| Page header | `default` | one `default`, others `outline` |
| Section action (next to a section title) | `default` | `outline`; `default` only as the main action of an otherwise empty page |
| Inside a card, sheet or dialog body (form footer, actions under a form, empty or setup card) | `default` | `outline`; Save `default`; Cancel/Discard `ghost` |
| Action inside a list or table row next to its text | `sm` / `icon-sm` | `outline` or `ghost` |
| Table row actions | `icon-sm` | `ghost`, "…" menu last |
| Dense rows and toolbars (log line actions, file selection bar, upload list, editor and log panel headers, the terminal tab strip, picker breadcrumbs, code block actions) | `xs` / `icon-xs` | `outline` or `ghost` |
| Action next to a field label (Add, Learn, Reset to default) | kit `TextButton` | |
| Chip: pick or toggle a value, preset or suggestion (log filters, extensions, countries, schedule presets) | kit `Chip` (24 px) | `selected` fills it, otherwise `outline` |
| Text action inside a sentence or row (Edit, Show all) | kit `TextButton` (`muted` for secondary) | |
| Navigation that looks like a button | kit `LinkButton` with `variant`/`size` | |
| Navigation inside a sentence | kit `TextLink` (`muted` for secondary) | |
| Sign-in, setup and consent forms (full width) | `lg` | primary `default`, others `outline` |
| Dialog and sheet footer | `default` | confirm `default` or `destructive`, Cancel `outline` |
| On one line with an input or select | `default`, so heights match | `outline`, or `default` for the submit |

- The app header, the sidebar and controls inside menus and popovers are compact chrome and keep `sm`; `/ui` shows every size.
- Controls in one form, card or toolbar share one height: buttons, inputs, selects, `SegmentedControl` and toggles are all `default` (32 px) unless they sit inside a dense row.
- A choice is never a `Button` whose variant swaps with the selection (ui-lint `selection-variant`): a value is a `Chip`, a select or a picker, an on/off is kit `Toggle` (`variant="outline"` next to other 32 px controls).
- A chip chooses a value; it never runs an action. Chips sit in a wrapping row of their own (`flex flex-wrap gap-1.5`), not in one row with 32 px controls. `Chip selected` sets `aria-pressed`; a suggestion chip that adds a value leaves `selected` out. Anything else at 24 px outside a dense row is a mistake.
- A button is as wide as its label. `w-full` only in sign-in, setup and consent forms and in a stacked phone footer; never in a centered card or empty state. A `role="combobox"` trigger is a field and takes the field width.
- `destructive` only for the confirm button of a destructive dialog or sheet footer (ui-lint `destructive-entry`). Entry points are `outline` with text, `ghost` for an icon in a row, or a `variant="destructive"` menu item.
- The "…" menu trigger is kit `ActionsTrigger` inside `DropdownMenu`: `ghost` `icon-sm` in rows, `header` for `outline` `icon` on page and sheet headers, `busy` swaps in a spinner, `label` overrides "Actions".
- Delete of the object a page or sheet shows lives in its "…" menu (last, after a separator) behind `ConfirmDialog`; row delete in tables goes through the row "…" menu too.
- No `className` that changes height, padding, radius, font size or weight, background, border or tone on `Button`, `LinkButton`, `Input`, `Textarea`, `SelectTrigger`, `Badge`. Layout classes and `font-mono` are fine. The kit is where such styling lives: a new look is a kit component or variant.
- Clickable table rows: kit `TableRow onActivate` (focusable, opens on click, Enter and Space), never a bare `onClick` (ui-lint `row-click`).
- No raw `<button>`. Whole rows, list items, steps and nav items use `RowButton`; copy values and inline actions use `TextButton`. A raw `<button>` is fine only in kit and as the `render` element of a primitive (`Tile`, `Item`, `Radio`).
- Never `<Button render={<RouterLink/>} nativeButton={false}>`: it announces a link as a button. Use `LinkButton`.
- No pill filters (`rounded-full` chips): a few options are a `SegmentedControl`, many a `Select` or line tabs.
- The loading state of a button is kit `Spinner`: it opens room next to the label and folds back, so the button never jumps; a spinner that replaces an icon takes `swap`. Nothing else animates a button's width.
- Icon-only buttons have an `aria-label`. A hint on hover is stock `Tooltip`; a native `title` is fine only for showing a full value or full date on hover.

## Sheets and dialogs

Which one (count logical values, not widgets: a 9-checkbox mode grid is one value):

| Right sheet | Dialog |
| --- | --- |
| Create or edit any top-level object (site, app, rule, channel, storage, certificate, network, volume, node), even with one field | Confirm, including a diff before apply |
| View an object opened from a row (`?<key>=<id>`) | A child record or an operation opened from a page with at most 4 values and no sections (database in an instance, role, address, archive, pull) |
| Any form or operation with more than 4 values, sections, tabs or steps | Show a result once (a secret, a join code, a job log) |
| Page settings; settings of a feature of an object go to a tab of that object's settings sheet (`PgSettingsSheet`) | |
| Editing a child inside an open sheet: a view inside the same sheet with a back button (`TerminalUsersSheet`), never a dialog on top | |

- Pages pass a width only, through kit `SheetContent size`, never a class, padding or borders: `sm` (default) small forms, `md` detail sheets, `lg` wide content (logs, editors), `xl` a whole object with its own actions or multi-section settings. Below 640 px every size fills the screen.
- Below 640 px kit `Sheet` and kit `Dialog` open as a bottom drawer (Base UI Drawer through stock `ui/drawer`): sheets nearly full height, dialogs as high as their content; a swipe down closes them through the same `onOpenChange` as Esc, so close guards apply. The kind is fixed while open. Confirmations (`AlertDialog`, `ConfirmDialog`) stay centered.
- Below 640 px `shell/BottomNav` replaces the sidebar trigger: Dashboard, Sites, Deploy, Alerts and More (every section, node switcher and user menu in a bottom sheet). Hidden on `bleed` pages (files, terminal, logs). Anything fixed or sticky to the bottom adds `var(--bottom-nav, 0px)` to its offset.
- Layout inside: stock `SheetHeader`, kit `SheetBody` (the scroll area; `className="gap-4 p-5"` for a plain form), kit `SheetSection` (`title`, `description`, `action`; divider between sections), stock `SheetFooter`. A Cancel + submit footer of a form in a sheet or dialog is `FormActions` (`form`, `busy`, `disabled`, `onCancel`, submit label as children): Cancel `outline`, both locked while busy. Busy state, field errors and the form message come from `useSubmit` (`composables/submit.ts`): `run(work, handle?)` clears them, ignores a canceled sudo, maps 422 fields (`known` sends other fields to the message; `prefix` may be a pattern).
- `SheetTitle` gets `font-mono` when the name is a path or id.
- Detail sheets (`NetworkSheet`, `ProcessDetailSheet`, `StackSheet`): title, a `StatusBadge`, a one-line description; actions on the header right (primary state action, then an icon button, then the "…" menu with Delete last). Under the header a facts strip (`grid grid-cols-2 sm:grid-cols-4 border-b px-5 py-3`, muted key over value), then `SheetSection` lists with flush rows linking to the related page.
- Sheets with several views use kit `Tabs` under the header. On phones the header wraps: title on its own row, actions below.
- A sheet opened from a list keeps its object while it animates out, so its content does not blank during the close.
- A disabled control whose reason is not visible next to it gets kit `DisabledHint` with the reason (no runtime, read-only zone, no sudo).
- Focus: keep stock initial focus. Where the first tabbable element is wrong, pass `initialFocus={ref}`; check it in the browser.
- `DialogContent` caps its height at the viewport; dialogs pass only a width. With a leading `DialogHeader` and a trailing `DialogFooter` only the body between them scrolls, otherwise the whole dialog does.
- Focus rings stay whole: a scroll or clip box keeps 4 px of padding around its controls (scroll boxes add `scroll-py`); full-width rows take an inset ring (`RowButton`, kit `TableRow`). `findProblems` in `e2e/checks.ts` flags a clipped ring.

## Empty, loading, errors

- An empty list inside a section is one muted row, `EmptyRow`, also inside table cells and sheet lists. A filtered list that matches nothing says so (`emptyFilter`). Stock `Empty` with an icon is for a page whose main content is empty or unavailable (Docker not installed).
- An empty state never repeats the header action (one button per action on screen).
- Skeletons have the shape and count of the real content. `useHeld`/`Held` keep the old view while the next one loads and dim it after 120 ms (`DIM_DELAY`); route progress shows for at least 400 ms.
- Errors in content use kit `ErrorAlert` (wraps long ids and multi-line text; a hand-built `Alert variant="destructive"` only with a title, an action or a description of its own layout: mono, a list, `break-all`; ui-lint `error-alert-by-hand`); warnings that need an action use `Alert variant="warning"` with the action on the right. Route render errors stay inside the app shell (`RouteErrorView`).
- Disabled controls say why (no sudo, missing scope, node offline).

## Dates and times

Everything goes through `web/src/composables/datetime.ts` (`formatTime`, `formatDay`, `formatDateTime`, ...) or the wrappers in `feedback.ts` (`formatDate`, `formatRelative`). They follow the formats from Settings, Profile. Never `Intl.DateTimeFormat` or `toLocale*String` on a date in a page.

## Text

- Every string exists in `locales/en.ts` and `locales/ru.ts`. Russian runs about a third longer: leave room, let text wrap.
- Long values (domains, image names, paths, errors) wrap inside their container and never push the page sideways.
- A command's label, tooltip, menu wording and accessible name name the same action on the same object.
- Write like a careful operator: short, concrete, sentence case. "Certificate {name} and its files will be removed." "No events yet."
- Say what happens and what to do. An empty choice gives a reason and a next step; "Nothing to choose from" is the last resort.
- Buttons start with a verb: Save, Deploy, Apply, Create. Confirm dialogs repeat the object: "Delete site?".
- No exclamation marks, no emoji, no marketing words. Brand names stay as they are: Shield, nginx, Docker.
- Icons are Lucide, line style, inheriting text color; no icon fonts. The brand mark (nested rounded squares) is only the product mark.

## React

- The React Compiler memoizes; do not add `useMemo`/`useCallback` for speed. Its correctness rules (`react/purity`, `refs`, `set-state-in-effect`, `set-state-in-render`, `static-components`, ...) are errors in `web/vite.config.ts`; files listed in the legacy override there only warn until fixed, and the list only shrinks.
- An effect that only derives a value or tells a parent about a change is a bug: derive in render, or act in the event handler. Effects synchronize with something outside React.

## Guards

- `cd web && bun run lint`: `vp check` (format, oxlint), `tsc`, then `node scripts/ui-lint.mjs`.
- `ui-lint` rules: `primitive-override`, `raw-text-size`, `raw-color`, `raw-size`, `direct-toast`, `kit-import`, `set-current-node`, `sudo-cancel-text`, `kpi-by-hand`, `facts-by-hand`, `fake-badge`, `menu-label-outside-group`, `native-datalist`, `spinner-swap`, `row-click`, `raw-button`, `card-header-in-page`, `destructive-entry`, `small-control`, `sheet-width-class`, `selection-variant`, `xs-control`, `error-alert-by-hand`, `row-name-small`, `table-row-border`, `small-prose`, `raw-date-format`, `family-label`, `iface-input`. It reads class strings in `className`, `cn(...)` and template literals, in `.tsx` and `.ts`, and skips `components/ui`. Each message says what is wrong, why, and what to use.
- `ui-lint.baseline.json` holds today's debt per file and rule. Counts only go down: `node scripts/ui-lint.mjs --update` lowers or removes entries and refuses to raise any. Raising a count needs the owner's sign-off.
- `bun run e2e` (about 30 minutes) opens every route at 1440 px light English and 400 px dark Russian with real, empty and long data, clicks through tabs, menus and dialogs, and checks sideways scroll, overlay overflow, empty popups, broken text, console and server errors. Every non-GET request is blocked. A new class of visual bug gets a check in `e2e/checks.ts`; it counts only after it failed on a build with the bug put back.

## Hit every surface

Before calling UI work done, walk this list and say which entries applied and how each was checked:

- Light and dark theme.
- 1440 px and 400 px wide; nothing scrolls sideways, header actions wrap.
- English and Russian; long Russian labels wrap.
- Empty data, one item, many items, very long values (names, paths, errors).
- Loading (skeleton shape, held old view) and error states (`Alert`, toast, route error).
- Keyboard: tab order, visible focus, Enter submits, Escape closes, arrow keys in tabs, menus and lists.
- No sudo, a token or user without the scope, sudo prompt canceled: controls disabled with a reason, no broken state after cancel.
- Remote node selected and node offline.
- Every entry point to the same action (page, sheet, command palette, header popovers, MCP/API) and the way back: enable/disable, hold/release, quarantine/restore, and the way to see each state.
- `/ui` updated for a new kit component or variant.
