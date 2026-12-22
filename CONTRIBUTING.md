# Contributing

Bug reports, fixes and translations are welcome. For a new feature or a larger change, open an issue first so we can
agree on the approach before you write the code. Issues and pull request descriptions can be written in English or
Russian.

Security issues go through a private report, never a public issue: see [SECURITY.md](SECURITY.md).

## Build and test

A Linux host with Go 1.27, bun 1.5 and a C compiler (tests run with the race detector). `make lint` also needs
golangci-lint 2.15, sqlc 1.31 and oasdiff 1.42. Browser tests need Chromium for Playwright:
`cd web && bunx playwright install chromium`.

```sh
make web build    # bin/ingrest with the UI embedded
make test         # Go and web unit tests; do not run `go test ./...`, it walks web/node_modules
make lint         # generated files, API compatibility, README translations, golangci-lint, web lint
```

After API or SQL query changes run `make generate` and commit the generated files.
Scenario tests (`test/vm`) need disposable VMs; maintainers run them before a release.

## Code

- Code, comments, commits and docs are in English.
- Endpoints are declared through `api.Register`: one source for OpenAPI, MCP tools and access checks.
- UI rules are in [docs/ui.md](docs/ui.md).
- A fix comes with a test that fails without it.

## Commits and pull requests

- One topic per pull request. Pull requests are squash-merged with their title as the commit message.
- Title in English, format `type(scope): subject`, for example `fix(backups): keep the last snapshot`; subject under
  50 characters.
  Types: `feat`, `fix`, `refactor`, `perf`, `test`, `docs`, `build`, `ci`, `chore`.
- CI runs the tests and linters on every pull request to `next`.

## Translations

English is the source. Keys and placeholders (`{{name}}`, `{seconds}`, `%s`, `%d`, `%q`) stay as they are; translate
only the text around them.

To fix a translation, edit the file of that language:

| What | File |
| --- | --- |
| Panel interface | `web/src/locales/<code>.ts` (source `en.ts`) |
| Web server error and challenge pages | `internal/edge/stubs/<code>.json` (source `en.json`) |
| Alert messages (Telegram, email, webhooks) | `internal/alerts/messages.go`, the `"<code>"` block of `catalog` |

The panel ships English and Russian. Languages we accept: Spanish (`es`), Simplified Chinese (`zh-Hans`),
Brazilian Portuguese (`pt-BR`), French (`fr`), Indonesian (`id`), German (`de`) and Japanese (`ja`). Other languages
are not planned.

To add one of these languages:

1. Copy `web/src/locales/en.ts` to `<code>.ts` and translate it. Plural keys follow the i18next suffixes of the
   language (`_one`, `_few`, `_many`, `_other`).
2. Add the language to `locales` and `bundles` in `web/src/i18n.ts` and to the bundle list in `web/src/i18n.test.ts`:
   the test fails on any missing key.
3. Copy `internal/edge/stubs/en.json` to `<code>.json` and translate it; the panel picks the file up by its name.
4. Alert settings offer every interface language: add a `"<code>"` block to `catalog` in `internal/alerts/messages.go`
   (missing keys fall back to English); in `internal/alerts/model.go` add the code to the `enum` tag of
   `AlertSettings.Language` and to the check in `normalize`, then run `make generate`.
5. A few places still choose between English and Russian by hand; add the new code there: `currentLocale` in
   `web/src/i18n.ts`, the locale in `web/src/components/settings/SettingsProfile.tsx`, date formats in
   `web/src/composables/datetime.ts`, the decimal comma in `web/src/pages/DashboardPage.tsx` and `MetricsPage.tsx`,
   `langNames` in `internal/aievents/service.go` and time units in `human` in `internal/alerts/eval.go`.

Check with `make web build` and `make test`.

## License

By contributing you agree that your work is licensed under [AGPL-3.0-only](LICENSE).
